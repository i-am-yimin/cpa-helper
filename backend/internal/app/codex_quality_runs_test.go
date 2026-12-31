package app

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"cpa-helper/backend/migrations"
	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
)

const qualityPath = "/api/codex-keeper/accounts/test.json/quality-"

func TestHealthQualityObservation(t *testing.T) {
	testQualityObservation(t, false)
}

func TestPostgresQualityObservation(t *testing.T) {
	testQualityObservation(t, true)
}

func testQualityObservation(t *testing.T, postgres bool) {
	for _, tc := range []struct {
		name        string
		dry, manual bool
		status      int
	}{
		{"scheduled", true, false, 0}, {"manual", false, true, 0}, {"manualDry", true, true, 0},
		{"scheduled401", true, false, 401}, {"manual401", false, true, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if postgres {
				t.Setenv("CPA_HELPER_DATABASE_URL", isolatedPostgres(t))
			}
			a, cfg, m := healthFixture(t)
			ctx := context.Background()
			cfg.CodexKeeper.DryRun = tc.dry
			if err := a.saveConfig(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			api := a.Routes()
			admin := requestJSONForPricingTest(t, api, "POST", "/api/auth/setup", map[string]any{"username": "admin", "password": "test-password", "nickname": "Admin"}, nil, nil)
			var before codexHealth
			requestJSONForPricingTest(t, api, "GET", qualityPath+"policy", nil, admin, &before)
			m.update(func(m *healthCore) { m.probeStatus = tc.status })
			p := before.Policy
			p.Models = []string{"test-model"}
			p.Fingerprint = false
			source := "scheduled"
			if tc.manual {
				source = "manual"
				// Even a completely unsaved policy can run. Retrying after a lost response must reuse the same job.
				body := map[string]any{"scope": before.Scope, "request_id": uuid.NewString(), "policy": p}
				var first, retry qualityRun
				requestJSONForPricingTest(t, api, "POST", qualityPath+"runs", body, admin, &first)
				requestJSONForPricingTest(t, api, "POST", qualityPath+"runs", body, admin, &retry)
				if first.ID == "" || first.ID != retry.ID || first.Status != "running" {
					t.Fatal(first, retry)
				}
				a.health.wg.Wait()
				if h, err := a.storedHealth(ctx, healthName); err != nil || h != nil {
					t.Fatalf("manual saved a policy: %+v %v", h, err)
				}
			} else {
				p.Enabled = true
				p.RetryMinutes = 0
				before.Policy = p
				before.Next = time.Now().Add(-time.Minute).UnixMilli()
				before.State.Incidents["test-model/ability"] = healthIncident{Phase: "observing", History: []int{90, 100, 80}, Streak: 1}
				if err := a.saveHealth(ctx, &before); err != nil {
					t.Fatal(err)
				}
				if err := a.qualityTick(ctx, cfg); err != nil {
					t.Fatal(err)
				}
			}
			var after codexHealth
			requestJSONForPricingTest(t, api, "GET", qualityPath+"policy", nil, admin, &after)
			next := before.Next
			if !tc.manual {
				next += int64(p.Minutes) * 60000
			}
			if after.Next != next || !reflect.DeepEqual(before.Policy, after.Policy) || !reflect.DeepEqual(before.State, after.State) {
				t.Fatalf("policy/incident mutation: %+v -> %+v", before, after)
			}
			want, calls := "degraded", 15
			if tc.status == 401 {
				want, calls = "failed", 1
			}
			last := after.LastCheck
			if last == nil || last.Source != source || last.Calls != calls || last.Status != want || last.Finished == 0 || !reflect.DeepEqual(last, after.Latest) {
				t.Fatalf("last check %+v latest %+v", last, after.Latest)
			}
			var history struct{ Runs []qualityReport }
			requestJSONForPricingTest(t, api, "GET", qualityPath+"runs?model=test-model", nil, admin, &history)
			if len(history.Runs) != 1 || history.Runs[0].RunID != last.ID || history.Runs[0].Source != source || history.Runs[0].Calls != calls {
				t.Fatalf("history %+v", history)
			}
			if !tc.manual {
				list, err := a.qualityAccounts(ctx)
				if err != nil || list[healthName] == nil || !reflect.DeepEqual(list[healthName].Latest, last) {
					t.Fatalf("badge %v %v", list, err)
				}
			}
			var effects int
			if err := a.db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM keeper_alerts)+(SELECT COUNT(*) FROM codex_renewals)").Scan(&effects); err != nil || effects != 0 {
				t.Fatalf("queued side effects: %d %v", effects, err)
			}
			m.update(func(m *healthCore) {
				if m.probes != calls || m.refreshes != 0 || m.mutations != 0 {
					t.Errorf("probes=%d refreshes=%d mutations=%d", m.probes, m.refreshes, m.mutations)
				}
			})
		})
	}
}

func TestHealthQualitySchedule(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	// Exercise the actual schema upgrade with a saved schedule and old reports.
	const oldVersion = 202612270001
	if a.db.Postgres {
		files, err := fs.Sub(migrations.PostgresFS, "postgres")
		if err != nil {
			t.Fatal(err)
		}
		provider, err := goose.NewProvider(goose.DialectPostgres, a.db.DB, files, goose.WithDisableGlobalRegistry(true))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = provider.DownTo(ctx, oldVersion); err != nil {
			t.Fatal(err)
		}
	} else if err := goose.DownToContext(ctx, a.db.DB, ".", oldVersion); err != nil {
		t.Fatal(err)
	}
	h, err := a.targetHealth(ctx, cfg, m.read())
	if err != nil {
		t.Fatal(err)
	}
	h.Policy.Enabled = true
	h.Policy.RetryMinutes = 0
	h.Policy.Fingerprint = false
	h.Policy.Models = []string{"test-model"}
	slot := time.Now().Add(-3 * time.Minute).UnixMilli()
	period := int64(h.Policy.Minutes) * 60000
	h.Next = slot - 3*period
	if err = a.saveHealth(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, err = a.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at,finished_at,calls)
 VALUES(?,'a',1,1,10,3),(?,'b',1,11,20,5)`, h.Scope, h.Scope); err != nil {
		t.Fatal(err)
	}
	if err = a.runMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	old, err := a.qualityAccounts(ctx)
	if err != nil || old[healthName] == nil || old[healthName].LastCheck == nil {
		t.Fatalf("missing migrated history: %v %v", old, err)
	}
	if r := old[healthName].LastCheck; r.Calls != 8 || r.Source != "scheduled" || r.Finished != 20 {
		t.Fatalf("incorrect migrated run: %+v", r)
	}
	j := &qualityJob{h: h, cycle: -1, run: qualityRun{ID: "stale", Source: "manual", Started: slot - period}}
	if ok, e := a.reserveQuality(ctx, j); e != nil || !ok {
		t.Fatal(ok, e)
	}
	if err = a.prepareQuality(ctx, time.UnixMilli(slot-1000)); err != nil {
		t.Fatal(err)
	}
	if err = a.prepareQuality(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	check := func(next int64, status string) {
		t.Helper()
		items, e := a.qualityAccounts(ctx)
		if e != nil {
			t.Fatal(e)
		}
		got := items[healthName]
		if got == nil || got.Next != next || got.Latest == nil || got.Latest.Status != status {
			t.Fatalf("expected slot %d status %s, got %+v", next, status, got)
		}
	}
	check(slot, "interrupted")
	j.cycle = -2
	j.run = qualityRun{ID: "manual", Source: "manual", Started: slot - 100, Status: "running"}
	if ok, e := a.reserveQuality(ctx, j); e != nil || !ok {
		t.Fatal(ok, e)
	}
	if err = a.qualityTick(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	check(slot, "running")
	if err = a.finishQuality(ctx, j, nil); err != nil {
		t.Fatal(err)
	}
	if err = a.qualityTick(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	check(slot+period, "degraded")
	if err = a.qualityTick(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	m.update(func(m *healthCore) {
		if m.probes != 15 {
			t.Errorf("expected exactly one scheduled run, got %d calls", m.probes)
		}
		m.item["disabled"] = true
	})
	if _, err = a.db.ExecContext(ctx, "UPDATE codex_health SET next_due=?", slot+1); err != nil {
		t.Fatal(err)
	}
	if err = a.qualityTick(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	check(slot+period+1, "skipped")
	items, err := a.qualityAccounts(ctx)
	if err != nil || items[healthName].LastCheck == nil || items[healthName].LastCheck.Status != "degraded" || items[healthName].Latest.Reason != "disabled" {
		t.Fatal(items, err)
	}

	// Verify qualityHistory returns both actual codex_checks rows AND cycle-level skipped runs,
	// and supports model filtering + composite (before, before_model) cursor pagination without dropping ties.
	api := a.Routes()
	admin := requestJSONForPricingTest(t, api, "POST", "/api/auth/setup", map[string]any{"username": "admin", "password": "test-password", "nickname": "Admin"}, nil, nil)
	var allHist struct {
		Runs    []qualityReport `json:"runs"`
		HasMore bool            `json:"has_more"`
	}
	requestJSONForPricingTest(t, api, "GET", qualityPath+"runs", nil, admin, &allHist)
	var foundSkipped, foundTestModel bool
	for _, r := range allHist.Runs {
		if r.Status == "skipped" && r.Model == "" && r.Reason == "disabled" {
			foundSkipped = true
		}
		if r.Model == "test-model" {
			foundTestModel = true
		}
	}
	if !foundSkipped || !foundTestModel || allHist.HasMore {
		t.Fatalf("history missing skipped or model row: skipped=%v model=%v hasMore=%v runs=%+v", foundSkipped, foundTestModel, allHist.HasMore, allHist.Runs)
	}

	var modelHist struct {
		Runs []qualityReport `json:"runs"`
	}
	requestJSONForPricingTest(t, api, "GET", qualityPath+"runs?model=test-model", nil, admin, &modelHist)
	if len(modelHist.Runs) != 1 || modelHist.Runs[0].Model != "test-model" {
		t.Fatalf("model-filtered history mismatch: %+v", modelHist.Runs)
	}

	// Insert two same-millisecond rows and confirm (before, before_model) keeps the second row.
	const tieTS = 555555
	if _, err = a.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at,finished_at,calls,report)
 VALUES(?,'alpha-model',100,?,?,1,'{}'),(?,'zeta-model',100,?,?,1,'{}')`, h.Scope, tieTS, tieTS+10, h.Scope, tieTS, tieTS+10); err != nil {
		t.Fatal(err)
	}
	var tiePage struct {
		Runs []qualityReport `json:"runs"`
	}
	requestJSONForPricingTest(t, api, "GET", qualityPath+"runs?before=555555&before_model=alpha-model", nil, admin, &tiePage)
	var foundZeta bool
	for _, r := range tiePage.Runs {
		if r.Model == "zeta-model" && r.Started == tieTS {
			foundZeta = true
		}
	}
	if !foundZeta {
		t.Fatalf("composite cursor dropped same-millisecond row zeta-model: %+v", tiePage.Runs)
	}
}

func TestHealthProbeDiagnosticDetails(t *testing.T) {
	// 1. CPA returns HTTP 502 with body -> reason="network", detail keeps status & body + step number.
	a1 := newQuotaTestApp(t)
	ctx := context.Background()
	srv502 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v8/management/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{
				map[string]any{"id": "id-1", "auth_index": "idx-1", "name": healthName, "provider": "codex", "type": "codex", "disabled": false, "account_id": "acct-1", "adopted": true},
			}})
		case "/v8/management/requests/api-call":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"upstream dial tcp reset by peer"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv502.Close)
	configureKeeperTestCPA(t, a1, srv502.URL, func(c *AppConfig) { c.CodexKeeper.DryRun = false })
	cfg1, err := a1.loadConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h1 := &codexHealth{Name: healthName, Scope: healthScope(cfg1, map[string]any{"id": "id-1", "account_id": "acct-1"}), Policy: defaultQualityPolicy(), State: guardState{Incidents: map[string]healthIncident{}}}
	if _, err := a1.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at) VALUES(?,?,1,1)`, h1.Scope, "test-model"); err != nil {
		t.Fatal(err)
	}
	q1 := &qualityProbe{app: a1, cfg: cfg1, h: h1, cycle: 1, report: &qualityReport{Model: "test-model"}, job: &qualityJob{run: qualityRun{Source: "manual"}}}
	s1 := q1.sample(ctx, "ability", 1, healthIncident{})
	if s1.Reason != "network" || !strings.Contains(s1.Detail, "第 1/5 题失败") || !strings.Contains(s1.Detail, "HTTP 502") || !strings.Contains(s1.Detail, "upstream dial tcp reset by peer") {
		t.Fatalf("unexpected 502 diagnostic sample: %+v", s1)
	}

	// 2. Upstream returns HTTP 503 inside api-call -> reason="http_503", detail preserves error body.
	a2 := newQuotaTestApp(t)
	srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v8/management/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{
				map[string]any{"id": "id-1", "auth_index": "idx-1", "name": healthName, "provider": "codex", "type": "codex", "disabled": false, "account_id": "acct-1", "adopted": true},
			}})
		case "/v8/management/requests/api-call":
			_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 503, "body": map[string]any{"error": map[string]any{"message": "server overloaded"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv503.Close)
	configureKeeperTestCPA(t, a2, srv503.URL, func(c *AppConfig) { c.CodexKeeper.DryRun = false })
	cfg2, err := a2.loadConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h2 := &codexHealth{Name: healthName, Scope: healthScope(cfg2, map[string]any{"id": "id-1", "account_id": "acct-1"}), Policy: defaultQualityPolicy(), State: guardState{Incidents: map[string]healthIncident{}}}
	if _, err := a2.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at) VALUES(?,?,1,1)`, h2.Scope, "test-model"); err != nil {
		t.Fatal(err)
	}
	q2 := &qualityProbe{app: a2, cfg: cfg2, h: h2, cycle: 1, report: &qualityReport{Model: "test-model"}, job: &qualityJob{run: qualityRun{Source: "manual"}}}
	s2 := q2.sample(ctx, "ability", 1, healthIncident{})
	if s2.Reason != "http_503" || !strings.Contains(s2.Detail, "HTTP 503") || !strings.Contains(s2.Detail, "server overloaded") {
		t.Fatalf("unexpected 503 diagnostic sample: %+v", s2)
	}

	// 3. DeadlineExceeded context error -> reason="timeout", detail mentions timeout.
	a3 := newQuotaTestApp(t)
	srvSlow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v8/management/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{
				map[string]any{"id": "id-1", "auth_index": "idx-1", "name": healthName, "provider": "codex", "type": "codex", "disabled": false, "account_id": "acct-1", "adopted": true},
			}})
		case "/v8/management/requests/api-call":
			time.Sleep(400 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srvSlow.Close)
	configureKeeperTestCPA(t, a3, srvSlow.URL, func(c *AppConfig) { c.CodexKeeper.DryRun = false })
	cfg3, err := a3.loadConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h3 := &codexHealth{Name: healthName, Scope: healthScope(cfg3, map[string]any{"id": "id-1", "account_id": "acct-1"}), Policy: defaultQualityPolicy(), State: guardState{Incidents: map[string]healthIncident{}}}
	if _, err := a3.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at) VALUES(?,?,1,1)`, h3.Scope, "test-model"); err != nil {
		t.Fatal(err)
	}
	q3 := &qualityProbe{app: a3, cfg: cfg3, h: h3, cycle: 1, report: &qualityReport{Model: "test-model"}, job: &qualityJob{run: qualityRun{Source: "manual"}}}
	tCtx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	_, reason3, detail3 := q3.askWithDetail(tCtx, "hello")
	if reason3 != "timeout" || !strings.Contains(detail3, "超时") {
		t.Fatalf("unexpected timeout result: reason=%q detail=%q", reason3, detail3)
	}
}

func TestHealthManualGuards(t *testing.T) {
	a, cfg, m := healthFixture(t)
	api := a.Routes()
	admin := requestJSONForPricingTest(t, api, "POST", "/api/auth/setup", map[string]any{"username": "admin", "password": "test-password", "nickname": "Admin"}, nil, nil)
	requestJSONForPricingTest(t, api, "POST", "/api/users", map[string]any{"username": "viewer", "password": "test-password", "nickname": "Viewer", "is_admin": false}, admin, nil)
	viewer := requestJSONForPricingTest(t, api, "POST", "/api/auth/login", map[string]any{"username": "viewer", "password": "test-password"}, nil, nil)
	p := defaultQualityPolicy()
	scope := healthScope(cfg, m.read())
	post := func(cookies []*http.Cookie, want int) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"scope": scope, "request_id": uuid.NewString(), "policy": p})
		req := httptest.NewRequest("POST", qualityPath+"runs", strings.NewReader(string(data)))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("want %d, got %d %s", want, w.Code, w.Body.String())
		}
	}
	post(viewer, 403)
	post(admin, 422)
	p.Models = []string{"other"}
	post(admin, 422)
	p.Models = []string{"test-model"}
	ctx := context.Background()
	unsaved := &qualityJob{h: &codexHealth{Scope: scope, Name: healthName}, cycle: -1,
		run: qualityRun{ID: "unsaved", Source: "manual", Status: "running", Started: 1}}
	if ok, err := a.reserveQuality(ctx, unsaved); err != nil || !ok {
		t.Fatal(ok, err)
	}
	active, err := a.qualityAccounts(ctx)
	if err != nil || active[healthName] == nil || active[healthName].Latest == nil || active[healthName].Latest.ID != "unsaved" {
		t.Fatalf("missing active manual check: %v %v", active, err)
	}
	if err = a.finishQuality(ctx, unsaved, nil); err != nil {
		t.Fatal(err)
	}
	m.update(func(m *healthCore) { m.item["disabled"] = true })
	post(admin, 409)
	m.update(func(m *healthCore) { m.item["disabled"] = false; m.item["account_id"] = "other" })
	post(admin, 409)
	m.update(func(m *healthCore) {
		if m.probes != 0 {
			t.Error("guard bypassed")
		}
		m.item["account_id"] = "account-A"
	})

	// Hold the first manual call open while another client and the scheduler
	// both try to run the same credential. The saved policy must not change.
	h, err := a.targetHealth(ctx, cfg, m.read())
	if err != nil {
		t.Fatal(err)
	}
	h.Policy.Models = p.Models
	h.Policy.Fingerprint = false
	h.Policy.Enabled = true
	h.Next = time.Now().Add(-time.Minute).UnixMilli()
	if err = a.saveHealth(ctx, h); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	m.update(func(m *healthCore) {
		m.beforeProbe = func() {
			close(started)
			select {
			case <-release:
			case <-time.After(10 * time.Second):
				t.Error("timed out waiting for overlapping requests")
			}
		}
	})
	p.Fingerprint = false
	p.Pass = 0 // The mock scores zero. A saved threshold of 60 would cause two retests.
	post(admin, 202)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no manual probe")
	}
	post(admin, 409)
	if err = a.qualityTick(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	close(release)
	a.health.wg.Wait()
	items, err := a.qualityAccounts(ctx)
	got := items[healthName]
	if err != nil || got == nil || got.LastCheck == nil || got.LastCheck.Calls != 5 || got.LastCheck.Status != "healthy" ||
		got.Next != h.Next || !reflect.DeepEqual(got.Policy, h.Policy) {
		t.Fatalf("manual draft or schedule was not isolated: %+v %v", got, err)
	}
}

func TestHealthActiveRetrySchedule(t *testing.T) {
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	h, err := a.targetHealth(ctx, cfg, m.read())
	if err != nil {
		t.Fatal(err)
	}
	h.Policy.Enabled = true
	h.Policy.Minutes = 360
	h.Policy.RetryMinutes = 10
	h.Policy.Models = []string{"test-model"}
	period := int64(h.Policy.Minutes) * 60000
	slot := time.Now().Add(-time.Minute).UnixMilli()
	h.Next = slot + period
	if err = a.saveHealth(ctx, h); err != nil {
		t.Fatal(err)
	}

	runFinish := func(id string, started int64, status, reason string) int64 {
		t.Helper()
		hCur, e := a.storedHealth(ctx, healthName)
		if e != nil || hCur == nil {
			t.Fatalf("storedHealth failed: %v %v", hCur, e)
		}
		hCur.Next = slot + period
		if e = a.saveHealth(ctx, hCur); e != nil {
			t.Fatal(e)
		}
		j := &qualityJob{
			h:     hCur,
			cycle: started,
			run:   qualityRun{ID: id, Source: "scheduled", Started: started, Status: status, Reason: reason},
		}
		if _, e = a.db.ExecContext(ctx, `INSERT INTO codex_quality_runs(id,scope,auth_name,cycle,source,started_at,status)
 VALUES(?,?,?,?,?,?,'running')`, id, hCur.Scope, hCur.Name, started, "scheduled", started); e != nil {
			t.Fatal(e)
		}
		before := time.Now().UnixMilli()
		if e = a.finishQuality(ctx, j, nil); e != nil {
			t.Fatal(e)
		}
		_ = before
		after, e := a.storedHealth(ctx, healthName)
		if e != nil || after == nil {
			t.Fatalf("after storedHealth failed: %v %v", after, e)
		}
		return after.Next
	}

	now := time.Now().UnixMilli()
	// 1st degraded -> retry in 10 min
	next1 := runFinish("r1", now-5000, "degraded", "")
	if next1 >= slot+period || next1 < now+9*60000 || next1 > now+11*60000 {
		t.Fatalf("expected ~10m retry after 1st degraded, got delta=%dms", next1-now)
	}
	// 2nd consecutive degraded -> exponential backoff to 20 min
	next2 := runFinish("r2", now-4000, "degraded", "")
	if next2 < now+19*60000 || next2 > now+21*60000 {
		t.Fatalf("expected ~20m retry after 2nd degraded, got delta=%dms", next2-now)
	}
	// observing resets delay back to base 10 min for fast 2/2 recovery
	next3 := runFinish("r3", now-3000, "observing", "")
	if next3 < now+9*60000 || next3 > now+11*60000 {
		t.Fatalf("expected ~10m retry on observing, got delta=%dms", next3-now)
	}
	// unknown with unsupported does NOT actively retry
	next4 := runFinish("r4", now-2000, "unknown", "unsupported")
	if next4 != slot+period {
		t.Fatalf("unsupported unknown should keep normal slot, got %d want %d", next4, slot+period)
	}
	// skipped does NOT actively retry
	next5 := runFinish("r5", now-1500, "skipped", "disabled")
	if next5 != slot+period {
		t.Fatalf("skipped should keep normal slot, got %d want %d", next5, slot+period)
	}
	// healthy breaks streak and keeps normal slot
	next6 := runFinish("r6", now-1000, "healthy", "")
	if next6 != slot+period {
		t.Fatalf("healthy should keep normal slot, got %d want %d", next6, slot+period)
	}
	// unknown with network actively retries at base 10m (streak reset by healthy)
	next7 := runFinish("r7", now-500, "unknown", "network")
	if next7 < now+9*60000 || next7 > now+11*60000 {
		t.Fatalf("expected ~10m retry on network unknown after healthy, got delta=%dms", next7-now)
	}
	// RetryMinutes=0 disables active retry
	hZero, _ := a.storedHealth(ctx, healthName)
	hZero.Policy.RetryMinutes = 0
	if err = a.saveHealth(ctx, hZero); err != nil {
		t.Fatal(err)
	}
	next8 := runFinish("r8", now-100, "degraded", "")
	if next8 != slot+period {
		t.Fatalf("RetryMinutes=0 should keep normal slot, got %d want %d", next8, slot+period)
	}
}

func TestHealthAnomalyDiagnosticDetails(t *testing.T) {
	p := defaultQualityPolicy()
	p.Confidence = 75
	p100, p0 := 1.0, 0.0
	badAnalysis := &lmfpd.Analysis{
		Decision:    "scored",
		Prediction:  "gpt-5.6-luna",
		UsedOutputs: 3,
		Probability: &p100,
		Results: []lmfpd.AnalysisResult{
			{Model: "gpt-5.6-luna", Score: 0.99, Probability: &p100},
			{Model: "m1", Score: 0.5, Probability: &p0},
			{Model: "m2", Score: 0.4, Probability: &p0},
			{Model: "m3", Score: 0.3, Probability: &p0},
			{Model: "m4", Score: 0.2, Probability: &p0},
			{Model: "gpt-6.3-astra", Score: 0.1, Probability: &p0},
		},
		Sequence: &lmfpd.Sequence{ModelLike: true, Autocorrelation: 0.123, SmallStepShare: 0.456},
	}
	outputs := []lmfpd.Output{
		{Text: strings.Repeat("12, ", 200), ExpectedCount: 300},
		{Text: strings.Repeat("34, ", 200), ExpectedCount: 300},
		{Text: strings.Repeat("56, ", 200), ExpectedCount: 300},
	}
	sBad := qualitySample{Kind: "fingerprint", Round: 1, Verdict: "unknown"}
	rankQualityWithContext(&sBad, "gpt-6.3-astra", p, badAnalysis, outputs, []string{"gpt-6.3-astra-2026", "gpt-5.6-luna", ""})
	if sBad.Verdict != "bad" {
		t.Fatalf("expected bad verdict, got %+v", sBad)
	}
	for _, want := range []string{"gpt-6.3-astra", "gpt-5.6-luna", "期望模型排名: #6", "上游返回 model: #1=gpt-6.3-astra-2026, #2=gpt-5.6-luna", "挑战 #1：有效数字 200/300"} {
		if !strings.Contains(sBad.Detail, want) {
			t.Fatalf("bad fingerprint detail missing %q:\n%s", want, sBad.Detail)
		}
	}

	// insufficient sample reports true parsed count and unredacted raw reply
	insOutputs := []lmfpd.Output{
		{Text: strings.Repeat("12, ", 200), ExpectedCount: 300},
		{Text: strings.Repeat("34, ", 200), ExpectedCount: 300},
		{Text: "Sorry, I cannot generate 300 random numbers right now.", ExpectedCount: 300},
	}
	insAnalysis := &lmfpd.Analysis{
		Decision:    "unscorable",
		UsedOutputs: 2,
		Evidence:    lmfpd.Evidence{Reason: "Received 2/3 valid samples."},
	}
	sIns := qualitySample{Kind: "fingerprint", Round: 3, Verdict: "unknown"}
	rankQualityWithContext(&sIns, "gpt-6.3-astra", p, insAnalysis, insOutputs, nil)
	if sIns.Reason != "insufficient" || !strings.Contains(sIns.Detail, "有效数字 1/300") || !strings.Contains(sIns.Detail, "Sorry, I cannot generate 300 random numbers right now.") {
		t.Fatalf("unexpected insufficient detail: %+v", sIns)
	}

	// qualityRun.include does not let round-3 insufficient mask a degraded run
	run := &qualityRun{Status: "running"}
	run.include(&qualityReport{
		Calls:   9,
		Outcome: map[string]string{"fingerprint": "degraded", "ability": "healthy"},
		Samples: []qualitySample{
			{Kind: "fingerprint", Round: 1, Verdict: "bad"},
			{Kind: "fingerprint", Round: 2, Verdict: "bad"},
			{Kind: "fingerprint", Round: 3, Verdict: "unknown", Reason: "insufficient"},
		},
	})
	if run.Status != "degraded" || run.Reason != "" {
		t.Fatalf("expected degraded with empty reason, got %+v", run)
	}

	// Ability bad verdict records score/threshold and failed Q&As
	a, cfg, m := healthFixture(t)
	ctx := context.Background()
	h, err := a.targetHealth(ctx, cfg, m.read())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at) VALUES(?,?,1,1)`, h.Scope, "test-model"); err != nil {
		t.Fatal(err)
	}
	q := &qualityProbe{app: a, cfg: cfg, h: h, cycle: 1, report: &qualityReport{Model: "test-model"}, job: &qualityJob{run: qualityRun{Source: "manual"}}}
	sAb := q.sample(ctx, "ability", 1, healthIncident{})
	if sAb.Verdict != "bad" || !strings.Contains(sAb.Detail, "得分 0/100（及格线 60）") || !strings.Contains(sAb.Detail, "Q1: 期望=") || !strings.Contains(sAb.Detail, "实际=incorrect") {
		t.Fatalf("unexpected ability bad detail: %+v", sAb)
	}
}
