package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type CollectorRunner struct {
	app              *App
	mu               sync.Mutex
	stop             chan struct{}
	done             chan struct{}
	lastRemoteSyncAt time.Time
	lastIdleWriteAt  time.Time
}

type collectorPatch struct {
	Running          *bool
	LastPollAt       *time.Time
	LastSuccessAt    *time.Time
	LastError        *string
	RemoteEnabledSet bool
	RemoteEnabled    *bool
	RecordsDelta     int
}

type respError string

func (e respError) Error() string {
	return string(e)
}

func NewCollectorRunner(app *App) *CollectorRunner {
	return &CollectorRunner{app: app}
}

func (r *CollectorRunner) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done != nil {
		select {
		case <-r.done:
		default:
			return
		}
	}
	r.stop = make(chan struct{})
	r.done = make(chan struct{})
	go r.loop()
}

func (r *CollectorRunner) Stop() {
	r.mu.Lock()
	stop := r.stop
	done := r.done
	if stop == nil || done == nil {
		r.mu.Unlock()
		return
	}
	select {
	case <-stop:
	default:
		close(stop)
	}
	r.mu.Unlock()
	<-done
}

func (r *CollectorRunner) loop() {
	defer func() {
		_ = r.updateState(context.Background(), collectorPatch{Running: boolPtr(false)})
		r.mu.Lock()
		if r.done != nil {
			close(r.done)
		}
		r.mu.Unlock()
	}()

	for {
		select {
		case <-r.stop:
			return
		default:
		}

		ctx := context.Background()
		cfg, err := r.app.loadConfig(ctx)
		if err != nil {
			r.setCollectorError(err, 10*time.Second)
			continue
		}
		collector := cfg.Collector
		if strings.TrimSpace(collector.ManagementKey) != "" {
			r.syncRemoteUsageEnabled(ctx, cfg)
		}
		if !collector.Enabled {
			_ = r.updateState(ctx, collectorPatch{Running: boolPtr(false)})
			if r.sleepOrStop(durationSeconds(minFloat(collector.PollIntervalSeconds, 5))) {
				return
			}
			continue
		}

		now := time.Now()
		messages, err := consumeRespQueue(ctx, collector)
		if err != nil {
			_ = r.updateState(ctx, collectorPatch{Running: boolPtr(true), LastPollAt: &now})
			r.setCollectorError(err, durationSeconds(collector.RetryIntervalSeconds))
			continue
		}
		inserted := 0
		for _, message := range messages {
			_, created, err := r.app.saveUsageMessage(ctx, []byte(message))
			if err != nil {
				_ = r.enqueueUsageDLQ(ctx, message, err)
				r.setCollectorError(err, durationSeconds(collector.RetryIntervalSeconds))
				continue
			}
			if created {
				inserted++
				r.app.enqueueKeeperCooldownUsage(cfg, message)
			}
		}
		inserted += r.replayUsageDLQ(ctx, cfg)
		successAt := time.Now()
		// Throttle idle collector_state DB writes to once every 30s when 0 records arrived.
		shouldPersist := inserted > 0 || r.lastIdleWriteAt.IsZero() || successAt.Sub(r.lastIdleWriteAt) >= 30*time.Second
		if shouldPersist {
			r.lastIdleWriteAt = successAt
			emptyError := ""
			_ = r.updateState(ctx, collectorPatch{
				Running:       boolPtr(true),
				LastPollAt:    &now,
				LastSuccessAt: &successAt,
				LastError:     &emptyError,
				RecordsDelta:  inserted,
			})
		}
		if inserted > 0 {
			r.app.publishEvent("usage.updated", map[string]any{"inserted": inserted}, false, 0)
			r.app.publishEvent("collector.status", map[string]any{"inserted": inserted}, true, 0)
		}
		if r.sleepOrStop(durationSeconds(collector.PollIntervalSeconds)) {
			return
		}
	}
}

func (r *CollectorRunner) enqueueUsageDLQ(ctx context.Context, payload string, cause error) error {
	now := time.Now()
	nextRetry := now.Add(30 * time.Second)
	errMsg := ""
	if cause != nil {
		errMsg = cause.Error()
		if len(errMsg) > 1000 {
			errMsg = errMsg[:1000]
		}
	}
	_, err := r.app.db.ExecContext(ctx, `
		INSERT INTO usage_ingest_dlq (payload, error_message, attempts, next_retry_at, created_at, updated_at)
		VALUES (?, ?, 1, ?, ?, ?)
	`, payload, errMsg, dbTime(nextRetry), dbTime(now), dbTime(now))
	return err
}

func (r *CollectorRunner) replayUsageDLQ(ctx context.Context, cfg AppConfig) int {
	const maxAttempts = 10
	now := time.Now()
	rows, err := r.app.db.QueryContext(ctx, `
		SELECT id, payload, attempts
		FROM usage_ingest_dlq
		WHERE next_retry_at <= ? AND attempts < ?
		ORDER BY next_retry_at ASC, id ASC
		LIMIT 50
	`, dbTime(now), maxAttempts)
	if err != nil {
		return 0
	}
	type dlqItem struct {
		id       int64
		payload  string
		attempts int
	}
	var items []dlqItem
	func() {
		defer rows.Close()
		for rows.Next() {
			var it dlqItem
			if err := rows.Scan(&it.id, &it.payload, &it.attempts); err == nil {
				items = append(items, it)
			}
		}
	}()
	inserted := 0
	for _, it := range items {
		_, created, err := r.app.saveUsageMessage(ctx, []byte(it.payload))
		if err != nil {
			attempts := it.attempts + 1
			backoff := time.Duration(1<<min(attempts, 8)) * 15 * time.Second
			errMsg := err.Error()
			if len(errMsg) > 1000 {
				errMsg = errMsg[:1000]
			}
			_, _ = r.app.db.ExecContext(ctx, `
				UPDATE usage_ingest_dlq
				SET attempts = ?, error_message = ?, next_retry_at = ?, updated_at = ?
				WHERE id = ?
			`, attempts, errMsg, dbTime(now.Add(backoff)), dbTime(now), it.id)
			continue
		}
		_, _ = r.app.db.ExecContext(ctx, `DELETE FROM usage_ingest_dlq WHERE id = ?`, it.id)
		if created {
			inserted++
			r.app.enqueueKeeperCooldownUsage(cfg, it.payload)
		}
	}
	return inserted
}

func (r *CollectorRunner) setCollectorError(err error, delay time.Duration) {
	message := fmt.Sprintf("%T: %s", err, err.Error())
	if len(message) > 2000 {
		message = message[:2000]
	}
	_ = r.updateState(context.Background(), collectorPatch{
		Running:   boolPtr(true),
		LastError: &message,
	})
	_ = r.sleepOrStop(delay)
}

func (r *CollectorRunner) sleepOrStop(delay time.Duration) bool {
	if delay <= 0 {
		delay = time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-r.stop:
		return true
	case <-timer.C:
		return false
	}
}

func (r *CollectorRunner) syncRemoteUsageEnabled(ctx context.Context, cfg AppConfig) {
	r.mu.Lock()
	if !r.lastRemoteSyncAt.IsZero() && time.Since(r.lastRemoteSyncAt) < time.Minute {
		r.mu.Unlock()
		return
	}
	r.lastRemoteSyncAt = time.Now()
	r.mu.Unlock()

	remoteEnabled, message := r.remoteUsageEnabled(ctx, cfg)
	patch := collectorPatch{RemoteEnabledSet: true, RemoteEnabled: remoteEnabled}
	if message != nil {
		patch.LastError = message
	} else if !cfg.Collector.Enabled {
		emptyError := ""
		patch.LastError = &emptyError
	}
	_ = r.updateState(ctx, patch)
}

func (r *CollectorRunner) remoteUsageEnabled(ctx context.Context, cfg AppConfig) (*bool, *string) {
	headers := managementHeaders(cfg.Collector.ManagementKey)
	target := makeURL(cfg.Collector.CLIProxyURL, "/v0/management/usage-statistics-enabled", nil)
	response, payload, err := doJSON(ctx, httpClient(8*time.Second), http.MethodGet, target, headers, nil)
	if err != nil {
		message := "远程 usage 开关查询失败：" + err.Error()
		return nil, &message
	}
	current := parseRemoteUsageEnabled(response, payload)
	if current != nil && *current {
		return current, nil
	}
	response, _, err = doJSON(ctx, httpClient(8*time.Second), http.MethodPut, target, headers, map[string]bool{"value": true})
	if err != nil {
		message := "远程 usage 开关开启失败：" + err.Error()
		return current, &message
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message := fmt.Sprintf("远程 usage 开关开启失败：HTTP %d", response.StatusCode)
		return current, &message
	}
	enabled := true
	return &enabled, nil
}

func parseRemoteUsageEnabled(response *http.Response, payload []byte) *bool {
	if response == nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil
	}
	var raw map[string]any
	if json.Unmarshal(payload, &raw) != nil {
		return nil
	}
	if value, ok := raw["usage-statistics-enabled"].(bool); ok {
		return &value
	}
	return nil
}

func (r *CollectorRunner) updateState(ctx context.Context, patch collectorPatch) error {
	state, err := r.app.collectorState(ctx)
	if err != nil {
		return err
	}
	if patch.Running != nil {
		state.Running = *patch.Running
	}
	if patch.LastPollAt != nil {
		state.LastPollAt = patch.LastPollAt
	}
	if patch.LastSuccessAt != nil {
		state.LastSuccessAt = patch.LastSuccessAt
	}
	if patch.LastError != nil {
		state.LastError = patch.LastError
	}
	if patch.RemoteEnabledSet {
		state.RemoteEnabled = patch.RemoteEnabled
	}
	state.RecordsCollected += patch.RecordsDelta

	var lastPoll, lastSuccess, lastError, remoteEnabled any
	if state.LastPollAt != nil {
		lastPoll = dbTime(*state.LastPollAt)
	}
	if state.LastSuccessAt != nil {
		lastSuccess = dbTime(*state.LastSuccessAt)
	}
	if state.LastError != nil && strings.TrimSpace(*state.LastError) != "" {
		lastError = *state.LastError
	}
	if state.RemoteEnabled != nil {
		remoteEnabled = *state.RemoteEnabled
	}
	_, err = r.app.db.ExecContext(ctx, `
		UPDATE collector_state
		SET running = ?, last_poll_at = ?, last_success_at = ?, last_error = ?,
		    remote_enabled = ?, records_collected = ?, updated_at = ?
		WHERE id = 1
	`, state.Running, lastPoll, lastSuccess, lastError, remoteEnabled, state.RecordsCollected, dbTime(time.Now()))
	return err
}

func consumeRespQueue(ctx context.Context, cfg CollectorConfig) ([]string, error) {
	if !usesRespQueueProtocol(cfg.CLIProxyURL) {
		return consumeHTTPUsageQueue(ctx, cfg)
	}
	return consumeRespQueueOverTCP(ctx, cfg)
}

func usesRespQueueProtocol(rawURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "redis", "resp", "tcp":
		return true
	default:
		return false
	}
}

func consumeHTTPUsageQueue(ctx context.Context, cfg CollectorConfig) ([]string, error) {
	query := url.Values{}
	query.Set("count", strconv.Itoa(cfg.BatchSize))
	response, payload, err := doJSON(
		ctx,
		httpClient(8*time.Second),
		http.MethodGet,
		makeURL(cfg.CLIProxyURL, "/v0/management/usage-queue", query),
		managementHeaders(cfg.ManagementKey),
		nil,
	)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("usage queue HTTP %d", response.StatusCode)
	}
	return decodeHTTPQueuePayload(payload)
}

func decodeHTTPQueuePayload(payload []byte) ([]string, error) {
	var rawItems []json.RawMessage
	if err := json.Unmarshal(payload, &rawItems); err != nil {
		return nil, err
	}
	items := make([]string, 0, len(rawItems))
	for _, rawItem := range rawItems {
		trimmed := strings.TrimSpace(string(rawItem))
		if trimmed == "" || trimmed == "null" {
			continue
		}
		var text string
		if err := json.Unmarshal(rawItem, &text); err == nil {
			if normalized := strings.TrimSpace(text); normalized != "" {
				items = append(items, normalized)
			}
			continue
		}
		items = append(items, string(rawItem))
	}
	return items, nil
}

func consumeRespQueueOverTCP(ctx context.Context, cfg CollectorConfig) ([]string, error) {
	parsed, err := url.Parse(cfg.CLIProxyURL)
	if err != nil {
		return nil, err
	}
	host := parsed.Hostname()
	if host == "" {
		host = "127.0.0.1"
	}
	port := parsed.Port()
	if port == "" {
		port = "8317"
	}
	dialer := net.Dialer{Timeout: 8 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	reader := bufio.NewReader(conn)
	if strings.TrimSpace(cfg.ManagementKey) != "" {
		if _, err := sendRespCommand(conn, reader, "AUTH", cfg.ManagementKey); err != nil {
			return nil, err
		}
	}
	result, err := sendRespCommand(conn, reader, "LPOP", cfg.QueueName, strconv.Itoa(cfg.BatchSize))
	if err != nil {
		var respErr respError
		if !errors.As(err, &respErr) {
			return nil, err
		}
		items := make([]string, 0, cfg.BatchSize)
		for i := 0; i < cfg.BatchSize; i++ {
			item, singleErr := sendRespCommand(conn, reader, "LPOP", cfg.QueueName)
			if singleErr != nil {
				return items, singleErr
			}
			decoded := decodeQueueItem(item)
			if decoded == nil {
				break
			}
			items = append(items, *decoded)
		}
		return items, nil
	}
	return decodeQueueResult(result), nil
}

func sendRespCommand(conn net.Conn, reader *bufio.Reader, parts ...string) (any, error) {
	var builder strings.Builder
	builder.WriteString("*")
	builder.WriteString(strconv.Itoa(len(parts)))
	builder.WriteString("\r\n")
	for _, part := range parts {
		builder.WriteString("$")
		builder.WriteString(strconv.Itoa(len([]byte(part))))
		builder.WriteString("\r\n")
		builder.WriteString(part)
		builder.WriteString("\r\n")
	}
	if _, err := io.WriteString(conn, builder.String()); err != nil {
		return nil, err
	}
	return readResp(reader)
}

func readResp(reader *bufio.Reader) (any, error) {
	prefix, err := reader.ReadByte()
	if err != nil {
		return nil, err
	}
	switch prefix {
	case '+':
		return readRespLine(reader)
	case '-':
		line, _ := readRespLine(reader)
		return nil, respError(line)
	case ':':
		line, err := readRespLine(reader)
		if err != nil {
			return nil, err
		}
		return strconv.Atoi(line)
	case '$':
		line, err := readRespLine(reader)
		if err != nil {
			return nil, err
		}
		length, err := strconv.Atoi(line)
		if err != nil {
			return nil, err
		}
		if length == -1 {
			return nil, nil
		}
		payload := make([]byte, length+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return nil, err
		}
		return payload[:length], nil
	case '*':
		line, err := readRespLine(reader)
		if err != nil {
			return nil, err
		}
		length, err := strconv.Atoi(line)
		if err != nil {
			return nil, err
		}
		if length == -1 {
			return nil, nil
		}
		items := make([]any, 0, length)
		for i := 0; i < length; i++ {
			item, err := readResp(reader)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return items, nil
	default:
		return nil, fmt.Errorf("未知 RESP 响应前缀：%q", prefix)
	}
}

func readRespLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func decodeQueueResult(value any) []string {
	if value == nil {
		return []string{}
	}
	if items, ok := value.([]any); ok {
		result := make([]string, 0, len(items))
		for _, item := range items {
			if decoded := decodeQueueItem(item); decoded != nil {
				result = append(result, *decoded)
			}
		}
		return result
	}
	if decoded := decodeQueueItem(value); decoded != nil {
		return []string{*decoded}
	}
	return []string{}
}

func decodeQueueItem(value any) *string {
	switch typed := value.(type) {
	case nil:
		return nil
	case []byte:
		text := string(typed)
		return &text
	case string:
		return &typed
	default:
		payload, err := json.Marshal(typed)
		if err != nil {
			return nil
		}
		text := string(payload)
		return &text
	}
}

func boolPtr(value bool) *bool {
	return &value
}

func durationSeconds(value float64) time.Duration {
	if value <= 0 {
		value = 1
	}
	return time.Duration(value * float64(time.Second))
}

func minFloat(left, right float64) float64 {
	if left < right {
		return left
	}
	return right
}
