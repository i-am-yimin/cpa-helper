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
