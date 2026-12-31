package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const healthName = "test.json"

type healthCore struct {
	sync.Mutex
	item                                                      map[string]any
	status, refreshes, probes, callbacks                      int
	probeStatus, mutations                                    int
	expectLimit                                               bool
	beforeProbe                                               func()
	wrongTarget, loginRequired, management401, refusePriority bool
}

func (m *healthCore) update(fn func(*healthCore)) {
	m.Lock()
	defer m.Unlock()
	fn(m)
}
func (m *healthCore) read() map[string]any {
	m.Lock()
	defer m.Unlock()
	return maps.Clone(m.item)
}

func healthFixture(t *testing.T) (*App, AppConfig, *healthCore) {
	t.Helper()
	a := newQuotaTestApp(t)
	m := &healthCore{status: 200, item: map[string]any{"id": "id-1", "auth_index": "idx-1", "name": healthName, "provider": "codex", "type": "codex", "disabled": false, "priority": 7, "email": "example@example.invalid", "account_id": "account-A", "access_token": "mock-before", "adopted": true}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.Lock()
		defer m.Unlock()
		if r.URL.Path == "/v8/management/requests/api-call" && m.beforeProbe != nil {
			wait := m.beforeProbe
			m.beforeProbe = nil
			m.Unlock()
			wait()
			m.Lock()
		}
		var body map[string]any
		if r.ContentLength > 0 {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		send := func(obj any) { _ = json.NewEncoder(w).Encode(obj) }
		switch r.URL.Path {
		case "/v8/management/credentials", "/v0/management/auth-files":
			if m.management401 {
				w.WriteHeader(401)
				return
			}
			item := maps.Clone(m.item)
			delete(item, "access_token")
			send(map[string]any{"files": []any{item}})
		case "/v0/management/auth-files/download":
			send(m.item)
		case "/v0/management/auth-files/models":
			send(map[string]any{"models": []any{map[string]any{"id": "test-model"}}})
		case "/v8/management/credentials/refresh":
			if body["name"] != healthName || body["auth_index"] != "idx-1" || r.Method != "POST" {
				t.Error("refresh not pinned")
			}
			m.refreshes++
			if m.loginRequired {
				m.item["requires_sign_in"] = true
				w.WriteHeader(500)
				return
			}
			m.status = 200
			send(map[string]any{"status": "ok"})
		case "/v0/management/api-call":
			if body["auth_index"] != m.item["auth_index"] {
				t.Error("usage not pinned to active index")
			}
			send(map[string]any{"status_code": m.status, "body": map[string]any{"plan_type": "plus", "rate_limit": map[string]any{"primary_window": map[string]any{"used_percent": 5, "limit_window_seconds": 18000}}}})
		case "/v8/management/requests/api-call":
			if body["auth_index"] != m.item["auth_index"] || body["url"] != "https://chatgpt.com/backend-api/codex/responses" || !strings.Contains(keeperString(body["data"]), "test-model") {
				t.Error("unattributed probe")
			}
			m.probes++
			if m.expectLimit && m.probes == 6 && keeperEffectivePriority(keeperIntPtr(m.item["priority"])) != -2 {
				t.Error("first finding did not limit priority before retesting")
			}
			if m.probeStatus != 0 {
				send(map[string]any{"status_code": m.probeStatus})
				return
			}
			send(map[string]any{"status_code": 200, "body": map[string]any{"status": "completed", "output": []any{map[string]any{"content": []any{map[string]any{"type": "output_text", "text": "incorrect"}}}}, "usage": map[string]any{"total_tokens": 9}}})
		case "/v0/management/auth-files/status", "/v0/management/auth-files/fields":
			m.mutations++
			if r.Method != "PATCH" || body["name"] != healthName {
				t.Error("unexpected mutation")
			}
			if disabled, ok := body["disabled"]; ok {
				m.item["disabled"] = disabled
			}
			if priority, ok := body["priority"]; ok && !m.refusePriority {
				m.item["priority"] = priority
			}
			send(map[string]any{"status": "ok"})
		case "/v8/management/oauth/auth-url":
			query := r.URL.Query()
			if query.Get("name") != healthName || query.Get("auth_index") != "idx-1" || query.Get("verify") != "false" {
				t.Error("unexpected login target")
			}
			id := "id-1"
			if m.wrongTarget {
				id = "another"
			}
			send(map[string]any{"target_auth_id": id, "state": "state-one", "url": "https://auth.openai.com/oauth/authorize?state=state-one"})
		case "/v8/management/oauth/callback":
			m.callbacks++
			send(map[string]string{"status": "ok"})
		case "/v8/management/oauth/status":
			send(map[string]string{"status": "ok", "auth_id": "id-1"})
		case "/v8/management/oauth/session":
			send(map[string]string{"status": "ok"})
		default:
			t.Errorf("unexpected CPA path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureKeeperTestCPA(t, a, server.URL, func(c *AppConfig) { c.CodexKeeper.DryRun = false; c.CodexKeeper.MaxRetries = 0 })
	cfg, e := a.loadConfig(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	return a, cfg, m
}

func TestHealthRenewalCoalescesAndIsolates401(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	m.update(func(m *healthCore) { m.status = 401 })
	for i := range 3 {
		if e := a.enqueueHealthRenewal(ctx, cfg, healthName, "idx-1", fmt.Sprint(i), time.Now()); e != nil {
			t.Fatal(e)
		}
	}
	if e := a.renewHealth(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	m.update(func(m *healthCore) {
		if m.refreshes != 1 || keeperBool(m.item["disabled"]) {
			t.Error("expected one successful refresh")
		}
		m.management401 = true
	})
	if _, e := a.recoverUnauthorized(ctx, cfg, healthName, "idx-1", true); !errors.Is(e, errHealthManagementAuth) {
		t.Fatalf("management 401 misclassified: %v", e)
	}
	if keeperBool(m.read()["disabled"]) {
		t.Fatal("management auth changed credential")
	}
	cfg.CodexKeeper.DryRun = true
	if _, e := a.recoverUnauthorized(ctx, cfg, healthName, "idx-1", true); e != nil {
		t.Fatal(e)
	}
}

func TestHealthLoginBindingAndPauseOwnership(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			a, cfg, m := healthFixture(t)
			ctx := context.Background()
			m.update(func(m *healthCore) {
				m.item["disabled"] = disabled
				m.item["requires_sign_in"] = true
				m.wrongTarget = true
			})
			for range 2 {
				if _, e := a.recoverUnauthorized(ctx, cfg, healthName, "idx-1", true); e != nil {
					t.Fatal(e)
				}
			}
			if !keeperBool(m.read()["disabled"]) {
				t.Fatal("terminal failure not paused")
			}
			var count int
			if e := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM keeper_alerts WHERE kind='auth'").Scan(&count); e != nil || count != 1 {
				t.Fatalf("auth alerts %d %v", count, e)
			}
			login := func(owner int, method, body string, tail ...string) (map[string]any, error) {
				w := httptest.NewRecorder()
				err := a.targetLogin(w, httptest.NewRequest(method, "/", strings.NewReader(body)), &AuthUser{ID: owner}, cfg, healthName, tail)
				var resp map[string]any
				_ = json.Unmarshal(w.Body.Bytes(), &resp)
				return resp, err
			}
			const request = `{"auth_index":"idx-1"}`
			if _, e := login(1, "POST", request); e == nil {
				t.Fatal("wrong target accepted")
			}
			m.update(func(m *healthCore) { m.wrongTarget = false })
			start, e := login(1, "POST", request)
			if e != nil {
				t.Fatal(e)
			}
			id := keeperString(start["id"])
			if _, e = login(2, "GET", "", id); e == nil {
				t.Fatal("wrong owner")
			}
			if _, e = login(1, "POST", `{"redirect_url":"http://localhost/?state=other&code=mock"}`, id, "callback"); e == nil {
				t.Fatal("wrong state accepted")
			}
			const callback = `{"redirect_url":"http://localhost/?state=state-one&code=mock"}`
			if _, e = login(1, "POST", callback, id, "callback"); e != nil {
				t.Fatal(e)
			}
			if _, e = login(1, "POST", callback, id, "callback"); e == nil {
				t.Fatal("callback replay")
			}
			if resp, e := login(1, "GET", "", id); e != nil || resp["status"] != "verifying" {
				t.Fatalf("early resume %v %v", resp, e)
			}
			m.update(func(m *healthCore) {
				m.item["access_token"] = "mock-after"
				m.item["auth_index"] = "idx-2"
				m.item["requires_sign_in"] = false
				delete(m.item, "priority")
			})
			if resp, e := login(1, "GET", "", id); e != nil || resp["status"] != "ok" {
				t.Fatalf("login failed %v %v", resp, e)
			}
			remote := m.read()
			if keeperBool(remote["disabled"]) != disabled || keeperEffectivePriority(keeperIntPtr(remote["priority"])) != 7 {
				t.Fatalf("wrong post-login state %v / %v", remote["disabled"], remote["priority"])
			}
			if _, e = login(1, "GET", "", id); e == nil {
				t.Fatal("replayed stale session")
			}
		})
	}
}

func TestHealthQualityCycleAndBudget(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	h, e := a.targetHealth(ctx, cfg, m.read())
	if e != nil {
		t.Fatal(e)
	}
	p := &h.Policy
	p.Enabled = true
	p.Fingerprint = false
	p.Models = []string{"test-model"}
	h.Next = 1
	if e = a.saveHealth(ctx, h); e != nil {
		t.Fatal(e)
	}
	m.update(func(m *healthCore) { m.expectLimit = true })
	if e = a.qualityTick(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	if e = a.qualityTick(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	h, e = a.storedHealth(ctx, healthName)
	if e != nil {
		t.Fatal(e)
	}
	const key = "test-model/ability"
	if h.State.Incidents[key].Phase != "degraded" || *h.State.Base != 7 || *h.State.Applied != -2 {
		t.Fatalf("bad incident %#v", h.State)
	}
	var calls int
	var report string
	if e = a.db.QueryRowContext(ctx, "SELECT calls,report FROM codex_checks").Scan(&calls, &report); e != nil || calls != 15 || !strings.Contains(report, `"detail":`) || !strings.Contains(report, "得分 0/100") || !strings.Contains(report, "实际=incorrect") || !strings.Contains(report, `"tokens":135`) {
		t.Fatalf("usage or anomaly detail: %d %s %v", calls, report, e)
	}
	if _, e = a.db.ExecContext(ctx, "UPDATE codex_checks SET calls=24,finished_at=0"); e != nil {
		t.Fatal(e)
	}
	q := qualityProbe{app: a, cfg: cfg, h: h, cycle: 1, report: &qualityReport{Model: "test-model"}}
	if _, reason := q.ask(ctx, "example"); reason != "budget" {
		t.Fatal(reason)
	}
	m.update(func(m *healthCore) {
		if m.probes != 15 {
			t.Error("expected 15 calls")
		}
	})
	if e = a.setCodexManualPriorityLocked(ctx, cfg, healthName, 12, false, m.read()); e != nil {
		t.Fatal(e)
	}
	for i := range 2 {
		h, e = a.storedHealth(ctx, healthName)
		if e != nil {
			t.Fatal(e)
		}
		if e = q.record(ctx, key, h.State.Incidents[key], "healthy", []qualitySample{{Verdict: "ok"}}); e != nil {
			t.Fatal(e)
		}
		want := []int{-2, 12}[i]
		if val := keeperEffectivePriority(keeperIntPtr(m.read()["priority"])); val != want {
			t.Fatalf("healthy %d priority %d", i, val)
		}
	}
}

func TestHealthScoring(t *testing.T) {
	p := defaultQualityPolicy()
	if p.Enabled || p.validate() != nil || p.Cap != -2 || p.Minutes != 360 || p.RetryMinutes != 10 {
		t.Fatal("incorrect defaults")
	}
	base := qualityBaseline([]int{20, 100, 100, 80, 100, 100})
	if base == nil || *base != 100 || scoreQuality(p, 60, base) != "bad" || scoreQuality(p, 60, nil) != "ok" || scoreQuality(p, 40, nil) != "bad" {
		t.Fatal("threshold or history")
	}
	bad := qualitySample{Candidate: "other", Verdict: "bad"}
	ok := qualitySample{Verdict: "ok"}
	u := qualitySample{Verdict: "unknown"}
	for _, v := range []struct {
		samples []qualitySample
		want    string
	}{
		{[]qualitySample{bad, ok, ok}, "healthy"}, {[]qualitySample{bad, u, bad}, "degraded"}, {[]qualitySample{bad, u, u}, "pending"}, {[]qualitySample{bad, {Candidate: "different", Verdict: "bad"}, ok}, "pending"}, {[]qualitySample{u}, "unknown"},
	} {
		if qualityOutcome(v.samples) != v.want {
			t.Fatal(v)
		}
	}
	state := healthIncident{Phase: "degraded", History: []int{80, 100, 100}}
	for _, phase := range []string{"healthy", "unknown", "healthy"} {
		state = applyQualityResult(state, phase, nil, 1)
	}
	if state.Phase != "observing" || state.Streak != 1 {
		t.Fatal("interrupted streak")
	}
	prob := .90
	analysis := &lmfpd.Analysis{Decision: "scored", UsedOutputs: 3, Probability: &prob, Prediction: "different", Results: []lmfpd.AnalysisResult{{Model: "desired"}}}
	sample := u
	rankQuality(&sample, "desired-latest", p, analysis)
	if sample.Verdict != "bad" {
		t.Fatal(sample)
	}
	sample = u
	rankQuality(&sample, "unsupported", p, analysis)
	if sample.Reason != "unsupported" || sample.Verdict != "unknown" {
		t.Fatal(sample)
	}
	for _, q := range qualityQuestions() {
		if !q.matches(q.answer) || q.matches("wrong") {
			t.Error("invalid answer key")
		}
	}
	sse := `data: {"type":"response.completed","response":{"status":"completed","output":[{"content":[{"type":"output_text","text":"42"}]}],"usage":{"total_tokens":18}}}`
	raw, _ := json.Marshal(map[string]any{"status_code": 200, "body": sse})
	if txt, n, reason := qualityText(raw); reason != "" || txt != "42" || n != 18 {
		t.Fatalf("SSE %q %d %s", txt, n, reason)
	}
	if _, _, reason := qualityText([]byte(`{"status_code":200,"body":"data: [DONE]"}`)); reason != "truncated" {
		t.Fatal(reason)
	}
}

func TestHealthAlertIsolationAndAccess(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	api := a.Routes()
	admin := requestJSONForPricingTest(t, api, "POST", "/api/auth/setup", map[string]any{"username": "admin", "password": "test-password", "nickname": "Admin"}, nil, nil)
	requestJSONForPricingTest(t, api, "POST", "/api/users", map[string]any{"username": "viewer", "password": "test-password", "nickname": "Viewer", "is_admin": false}, admin, nil)
	viewer := requestJSONForPricingTest(t, api, "POST", "/api/auth/login", map[string]any{"username": "viewer", "password": "test-password"}, nil, nil)
	for _, path := range []string{"/api/alerts", "/api/codex-keeper/health", "/api/codex-keeper/accounts/test.json/quality-policy", "/api/codex-keeper/accounts/test.json/quality-runs"} {
		upstreamUsageTestExpectStatus(t, api, path, viewer, 403)
	}
	var current codexHealth
	const policyPath = "/api/codex-keeper/accounts/test.json/quality-policy"
	requestJSONForPricingTest(t, api, "GET", policyPath, nil, admin, &current)
	current.Policy.Enabled = true
	current.Policy.Models = []string{"test-model"}
	requestJSONForPricingTest(t, api, "PUT", policyPath, current.Policy, admin, &current)
	if current.Policy.Version != 1 || current.Next <= time.Now().UnixMilli() {
		t.Fatalf("not scheduled %#v", current)
	}
	t.Setenv("CPA_HELPER_ALERT_WEBHOOK_URL", "https://example.invalid/hidden-test-token")
	c := alertChannel{Enabled: true, Events: []string{"auth", "quality"}, Template: `{"text":"{{message}}"}`}
	requestJSONForPricingTest(t, api, "PUT", "/api/alerts/channels/webhook", c, admin, nil)
	h, err := a.targetHealth(ctx, cfg, m.read())
	if err != nil {
		t.Fatal(err)
	}
	if err = a.saveHealth(ctx, h, healthNotice{"auth", "test"}, healthNotice{"quality", "model"}, healthNotice{"auth_recovered", "login restored"}); err != nil {
		t.Fatal(err)
	}
	var feed struct {
		Events   []healthAlert           `json:"events"`
		Channels map[string]alertChannel `json:"channels"`
	}
	requestJSONForPricingTest(t, api, "GET", "/api/alerts", nil, admin, &feed)
	raw, _ := json.Marshal(feed)
	if strings.Contains(string(raw), "hidden-test-token") || len(feed.Events) != 3 || !feed.Channels["webhook"].Configured {
		t.Fatal("alert feed invalid")
	}
	for _, event := range feed.Events {
		if event.Deliveries["inbox"] != "sent" || len(event.Deliveries) != map[bool]int{true: 1, false: 2}[event.Kind == "recovered"] {
			t.Fatal("incorrect channel fanout")
		}
		if (event.Kind == "auth") != (event.Resolved > 0) {
			t.Fatalf("wrong event cancelled: %s", event.Kind)
		}
		if event.Kind == "quality" {
			requestJSONForPricingTest(t, api, "POST", "/api/alerts/"+event.ID+"/ack", nil, admin, nil)
		}
	}
	var summary struct {
		Unread int `json:"unread"`
	}
	requestJSONForPricingTest(t, api, "GET", "/api/codex-keeper/health", nil, admin, &summary)
	if summary.Unread != 1 {
		t.Fatalf("unread=%d", summary.Unread)
	}
	data, err := notificationPayload(c.Template, healthAlert{Ref: "test", Message: "quoted \"example\"\nline"})
	if err != nil || !json.Valid(data) {
		t.Fatal("invalid template escaping")
	}
	if _, err = notificationPayload(`{"text":"bad"}`, healthAlert{}); err == nil {
		t.Fatal("no placeholder allowed")
	}
}

func TestHealthUsageDedupeAndRepair(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	now := time.Now()
	for _, provider := range []string{"codex", "codex", "antigravity"} {
		data, _ := json.Marshal(map[string]any{"provider": provider, "timestamp": now, "failed": true, "model": "test-model", "auth_name": healthName, "fail": map[string]any{"status_code": 401}})
		if _, _, err := a.saveUsageMessage(ctx, data); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := a.db.QueryRowContext(ctx, "SELECT count(*) FROM codex_renewals").Scan(&n); err != nil || n != 1 {
		t.Fatalf("queue %d %v", n, err)
	}
	m.update(func(m *healthCore) { m.status = 401; m.loginRequired = true })
	if err := a.renewHealth(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	h, err := a.storedHealth(ctx, healthName)
	if err != nil || h == nil || h.State.Auth != "required" || !h.State.OwnPause {
		t.Fatal("grant rejection not recognized")
	}
	h.State.Incidents["test-model/ability"] = healthIncident{Phase: "pending"}
	m.update(func(m *healthCore) { m.refusePriority = true })
	if err = a.reconcileHealth(ctx, cfg, h); err == nil || h.Pending == 0 || h.State.SyncError == "" {
		t.Fatal("accepted a write without readback")
	}
	h.Pending = 1
	if err = a.saveHealth(ctx, h); err != nil {
		t.Fatal(err)
	}
	m.update(func(m *healthCore) { m.refusePriority = false })
	if err = a.repairHealth(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	h, err = a.storedHealth(ctx, healthName)
	if err != nil || h.Pending != 0 || *h.State.Applied != -2 || !keeperBool(m.read()["disabled"]) {
		t.Fatal("repair lost pause")
	}
}

func TestHealthPriorityAndTargets(t *testing.T) {
	h := &codexHealth{Policy: defaultQualityPolicy(), State: guardState{Incidents: map[string]healthIncident{"a/ability": {Phase: "degraded"}, "b/ability": {Phase: "pending"}}}}
	delete(h.State.Incidents, "a/ability")
	low := -5
	if *h.limit(&low) != -5 || *h.limit(nil) != -2 {
		t.Fatal("unexpected priority")
	}
	delete(h.State.Incidents, "b/ability")
	if h.limit(nil) != nil {
		t.Fatal("unset priority lost")
	}
	p := h.Policy
	p.Cap = -1
	if p.validate() == nil {
		t.Fatal("reserved priority allowed")
	}
	file := map[string]any{"type": "codex", "name": "one", "auth_index": "a", "disabled": false}
	alt := maps.Clone(file)
	alt["name"] = "two"
	if _, e := healthTarget([]map[string]any{file, alt}, "one", ""); e == nil {
		t.Fatal("ambiguous auth index accepted")
	}
}

func TestPostgresHealth(t *testing.T) {
	for name, fn := range map[string]func(*testing.T){
		"cycle": TestHealthQualityCycleAndBudget, "alerts": TestHealthAlertIsolationAndAccess, "queue": TestHealthUsageDedupeAndRepair,
		"schedule": TestHealthQualitySchedule, "guards": TestHealthManualGuards,
	} {
		t.Run(name, func(t *testing.T) { t.Setenv("CPA_HELPER_DATABASE_URL", isolatedPostgres(t)); fn(t) })
	}
}

type healthMockTransport func(*http.Request) (*http.Response, error)

func (f healthMockTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHealthChannelRetries(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	t.Setenv("CPA_HELPER_ALERT_WEBHOOK_URL", "https://example.invalid/alert")
	t.Setenv("CPA_HELPER_ALERT_TELEGRAM_CHAT_ID", "mock-chat")
	t.Setenv("CPA_HELPER_ALERT_TELEGRAM_TOKEN", "mock-token")
	for _, kind := range []string{"webhook", "telegram"} {
		c := alertChannel{Kind: kind, Enabled: true, Events: []string{"quality"}, Template: `{"text":"{{message}}","id":"{{id}}"}`}
		b, _ := json.Marshal(c)
		if _, e := a.db.ExecContext(ctx, "INSERT INTO keeper_channels(kind,config_json) VALUES(?,?)", kind, string(b)); e != nil {
			t.Fatal(e)
		}
	}
	calls := map[string]int{}
	a.health.alertTransport = healthMockTransport(func(r *http.Request) (*http.Response, error) {
		host := r.URL.Hostname()
		calls[host]++
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), healthName) || strings.Contains(string(b), "mock-token") || !strings.Contains(string(b), "Codex-") || r.Header.Get("Idempotency-Key") == "" {
			t.Error("unmasked or untraceable delivery")
		}
		code := 200
		if host == "example.invalid" && calls[host] == 1 {
			code = 429
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	h, e := a.targetHealth(ctx, cfg, m.read())
	if e != nil {
		t.Fatal(e)
	}
	if e = a.saveHealth(ctx, h, healthNotice{"quality", "test-model"}); e != nil {
		t.Fatal(e)
	}
	dry := cfg
	dry.CodexKeeper.DryRun = true
	if e = a.deliverHealth(ctx, dry); e != nil || len(calls) != 0 {
		t.Fatal("dry run sent a notification")
	}
	if e = a.deliverHealth(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	if _, e = a.db.ExecContext(ctx, "UPDATE keeper_deliveries SET next_at=0 WHERE status='retry'"); e != nil {
		t.Fatal(e)
	}
	if e = a.deliverHealth(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	if calls["example.invalid"] != 2 || calls["api.telegram.org"] != 1 {
		t.Fatal(calls)
	}
	if e = a.saveHealth(ctx, h, healthNotice{"quality", "test-model"}, healthNotice{"quality_recovered", "resolved"}); e != nil {
		t.Fatal(e)
	}
	if e = a.deliverHealth(ctx, cfg); e != nil {
		t.Fatal(e)
	}
	if calls["example.invalid"] != 2 || calls["api.telegram.org"] != 1 {
		t.Fatal("stale alert sent after recovery")
	}
}
