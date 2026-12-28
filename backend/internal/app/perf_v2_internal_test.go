package app

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPhase2SSEAndCardShopsCache(t *testing.T) {
	t.Setenv("CPA_HELPER_DATA_DIR", t.TempDir())
	var shopHits atomic.Int32
	shopServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shopHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"shops":[{"name":"Demo Shop","url":"https://shop.example"}]}`))
	}))
	defer shopServer.Close()
	t.Setenv("CPA_HELPER_CARD_SHOPS_URL", shopServer.URL)

	app, err := NewWithOptions(t.Context(), NewOptions{Migrate: true})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}
	defer app.Close()

	handler := app.Routes()
	cookies := requestJSONForPricingTest(t, handler, http.MethodPost, "/api/auth/setup", map[string]any{
		"username": "admin",
		"password": "StrongPassword123!",
		"nickname": "Admin",
	}, nil, nil)

	// 1. CardShops TTL cache deduplicates repeated fetches.
	var shopsResp map[string]any
	requestJSONForPricingTest(t, handler, http.MethodGet, "/api/card-shops", nil, cookies, &shopsResp)
	requestJSONForPricingTest(t, handler, http.MethodGet, "/api/card-shops", nil, cookies, &shopsResp)
	if got := shopHits.Load(); got != 1 {
		t.Fatalf("card-shops upstream hits = %d, want 1 (cached)", got)
	}
	// Explicit refresh=1 bypasses cache.
	requestJSONForPricingTest(t, handler, http.MethodGet, "/api/card-shops?refresh=1", nil, cookies, &shopsResp)
	if got := shopHits.Load(); got != 2 {
		t.Fatalf("card-shops upstream hits after refresh=1 = %d, want 2", got)
	}

	// 2. SSE /api/events delivers connected handshake and published topic events.
	srv := httptest.NewServer(handler)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "event: connected") {
		t.Fatalf("expected connected event, got %q (err=%v)", line, err)
	}
	// Consume connected data + blank line.
	_, _ = reader.ReadString('\n')
	_, _ = reader.ReadString('\n')

	app.publishEvent("keeper.status", map[string]any{"healthy": 5}, true, 0)
	eventLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(eventLine, "event: keeper.status") {
		t.Fatalf("expected keeper.status event, got %q (err=%v)", eventLine, err)
	}
}

func BenchmarkLoadConfigCached(b *testing.B) {
	b.Setenv("CPA_HELPER_DATA_DIR", b.TempDir())
	app, err := NewWithOptions(context.Background(), NewOptions{Migrate: true})
	if err != nil {
		b.Fatalf("NewWithOptions: %v", err)
	}
	defer app.Close()

	ctx := context.Background()
	if _, err := app.loadConfig(ctx); err != nil {
		b.Fatalf("warm loadConfig: %v", err)
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := app.loadConfig(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoadConfigUncachedDB(b *testing.B) {
	b.Setenv("CPA_HELPER_DATA_DIR", b.TempDir())
	app, err := NewWithOptions(context.Background(), NewOptions{Migrate: true})
	if err != nil {
		b.Fatalf("NewWithOptions: %v", err)
	}
	defer app.Close()

	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		app.invalidateConfigCache()
		if _, err := app.loadConfig(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadinessCached(b *testing.B) {
	b.Setenv("CPA_HELPER_DATA_DIR", b.TempDir())
	app, err := NewWithOptions(context.Background(), NewOptions{Migrate: true})
	if err != nil {
		b.Fatalf("NewWithOptions: %v", err)
	}
	defer app.Close()

	ctx := context.Background()
	if _, err := app.Readiness(ctx); err != nil {
		b.Fatalf("warm Readiness: %v", err)
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := app.Readiness(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteJSONFastPath(b *testing.B) {
	type sampleItem struct {
		ID      int     `json:"id"`
		Name    string  `json:"name"`
		Tokens  int64   `json:"tokens"`
		CostUSD float64 `json:"cost_usd"`
		Active  bool    `json:"active"`
	}
	items := make([]sampleItem, 200)
	for i := range items {
		items[i] = sampleItem{ID: i, Name: "gpt-5", Tokens: 123456, CostUSD: 0.42, Active: true}
	}
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		writeJSON(rec, http.StatusOK, items)
	}
}
