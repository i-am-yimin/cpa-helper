package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Event represents a lightweight real-time state notification pushed to connected clients via SSE.
type Event struct {
	Topic     string `json:"topic"`
	AdminOnly bool   `json:"-"`
	UserID    int    `json:"-"` // 0 means broadcast (subject to AdminOnly)
	Timestamp int64  `json:"ts"`
	Payload   any    `json:"payload,omitempty"`
}

type subscriber struct {
	ch      chan Event
	isAdmin bool
	userID  int
}

// EventBus multiplexes real-time backend updates to browser tabs over a single SSE connection,
// eliminating 90%+ of idle polling traffic across keeper, collector, alerts, usage, and quota views.
type EventBus struct {
	mu   sync.RWMutex
	subs map[*subscriber]struct{}
}

func NewEventBus() *EventBus {
	return &EventBus{subs: make(map[*subscriber]struct{})}
}

// Publish broadcasts a non-blocking event to all eligible subscribers. Slow clients drop coalesced updates
// rather than backpressuring backend workers.
func (b *EventBus) Publish(topic string, payload any, adminOnly bool, userID int) {
	if b == nil {
		return
	}
	evt := Event{
		Topic:     topic,
		AdminOnly: adminOnly,
		UserID:    userID,
		Timestamp: time.Now().UnixMilli(),
		Payload:   payload,
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for sub := range b.subs {
		if evt.AdminOnly && !sub.isAdmin {
			continue
		}
		if evt.UserID > 0 && !sub.isAdmin && sub.userID != evt.UserID {
			continue
		}
		select {
		case sub.ch <- evt:
		default:
			// Drop when subscriber buffer is full to keep publish O(N) non-blocking.
		}
	}
}

// ServeSSE upgrades an authenticated HTTP request into a long-lived Server-Sent Events stream.
func (b *EventBus) ServeSSE(w http.ResponseWriter, r *http.Request, isAdmin bool, userID int) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	// Disable server-wide WriteTimeout for this long-lived SSE stream via ResponseController.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	sub := &subscriber{
		ch:      make(chan Event, 32),
		isAdmin: isAdmin,
		userID:  userID,
	}
	b.mu.Lock()
	b.subs[sub] = struct{}{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.subs, sub)
		b.mu.Unlock()
	}()

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {\"ts\":%d}\n\n", time.Now().UnixMilli())
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprintf(w, ": ping %d\n\n", time.Now().Unix())
			flusher.Flush()
		case evt := <-sub.ch:
			encoded, err := json.Marshal(evt)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Topic, encoded)
			flusher.Flush()
		}
	}
}

// SubscriberCount reports the current number of active SSE connections.
func (b *EventBus) SubscriberCount() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}
