package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBusinessUsageSignalsHysteresis(t *testing.T) {
	for _, tc := range []struct {
		u                   businessUsage
		failure, latency    bool
		failKnown, latKnown bool
	}{
		{businessUsage{4, 4, 0, 0}, false, false, false, false},
		{businessUsage{10, 2, 10, 3}, true, true, true, true},
		{businessUsage{100, 10, 100, 15}, false, false, false, false},
		{businessUsage{100, 5, 100, 10}, false, false, true, true},
	} {
		ss := usageBusinessSignals("gateway", tc.u)
		if ss[0].active != tc.failure || ss[0].known != tc.failKnown || ss[1].active != tc.latency || ss[1].known != tc.latKnown {
			t.Fatalf("unexpected signals: %+v", ss)
		}
	}
}

func TestBusinessQuotaSignalsFreshAndDisabled(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	stale := now.Add(-time.Hour)
	p := &codexQuotaPolicy{CheckedAt: &now, Observations: []codexQuotaObservation{{Window: "5h", Remaining: 0, ResetAt: &reset}, {Window: "week", Remaining: 98, ResetAt: &reset}, {Window: "unknown", Remaining: 0}, {Window: "5h", Remaining: 0, ResetAt: &stale}}}
	ss := quotaBusinessSignals("private@email.example", p, now)
	if len(ss) != 2 || !ss[0].active || !ss[0].known || ss[1].active || !ss[1].known {
		t.Fatalf("quota: %+v", ss)
	}
	if strings.Contains(ss[0].scope, "private") || strings.Contains(ss[0].message, "private") {
		t.Fatal("credential leaked")
	}
	p.CheckedAt = &stale
	if len(quotaBusinessSignals("credential", p, now)) != 0 {
		t.Fatal("stale quota evaluated")
	}
	p.CheckedAt = &now
	p.ManualDisabled = true
	if len(quotaBusinessSignals("credential", p, now)) != 0 {
		t.Fatal("manual disabled evaluated")
	}
}

func TestBusinessQualitySignals(t *testing.T) {
	p := qualityPolicy{Fingerprint: true, Ability: true}
	r := businessQualityReport{scope: "scope", model: "target", policy: p, report: qualityReport{Samples: []qualitySample{{Kind: "fingerprint", Verdict: "bad", Candidate: "other"}, {Kind: "fingerprint", Verdict: "bad", Candidate: "other"}, {Kind: "ability", Verdict: "ok"}}}}
	ss := qualityBusinessSignals([]businessQualityReport{r})
	if len(ss) != 3 || ss[0].active || !ss[0].known || !ss[1].active || !ss[1].known || ss[2].known {
		t.Fatalf("quality: %+v", ss)
	}
	r.report.Samples = []qualitySample{{Kind: "fingerprint", Verdict: "ok"}, {Kind: "ability", Verdict: "ok"}}
	if qualityBusinessSignals([]businessQualityReport{r})[1].known {
		t.Fatal("one healthy run resolved")
	}
	if !qualityBusinessSignals([]businessQualityReport{r, r})[1].known {
		t.Fatal("two healthy runs did not resolve")
	}
	r.report.Samples = []qualitySample{{Kind: "fingerprint", Verdict: "unknown", Reason: "management_401"}}
	if qualityBusinessSignals([]businessQualityReport{r})[0].known {
		t.Fatal("management failure treated as credential failure")
	}
	r.report.Samples[0].Reason = "http_401"
	if !qualityBusinessSignals([]businessQualityReport{r})[0].active {
		t.Fatal("credential failure missing")
	}
}

func TestBusinessAlertTransitionsAndDryRunDelivery(t *testing.T) {
	a, cfg, _ := healthFixture(t)
	ctx := context.Background()
	t.Setenv("CPA_HELPER_ALERT_BUSINESS_ENABLED", "true")
	t.Setenv("CPA_HELPER_ALERT_WEBHOOK_URL", "https://example.invalid/alert")
	c := alertChannel{Kind: "webhook", Enabled: true, Events: []string{"failure", "recovered"}, Template: `{"text":"{{message}}","id":"{{id}}"}`}
	raw, _ := json.Marshal(c)
	if _, err := a.db.ExecContext(ctx, "INSERT INTO keeper_channels(kind,config_json) VALUES(?,?)", c.Kind, string(raw)); err != nil {
		t.Fatal(err)
	}
	s := businessSignal{scope: businessScope("failure-rate", "gateway"), kind: "failure", message: "safe message", recovery: "recovery", known: true, active: true}
	observe := func(s businessSignal) {
		t.Helper()
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = a.observeBusinessSignal(ctx, tx, s); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	observe(s)
	observe(s)
	var count int
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM keeper_alerts WHERE scope=?", s.scope).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedupe count %d, err %v", count, err)
	}
	calls := 0
	a.health.alertTransport = healthMockTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "CPA-failure-rate-") {
			t.Errorf("missing business reference: %s", b)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})
	dry := cfg
	dry.CodexKeeper.DryRun = true
	if err := a.deliverHealth(ctx, dry); err != nil || calls != 1 {
		t.Fatalf("business delivery in check-only: calls=%d err=%v", calls, err)
	}
	s.known = false
	s.active = false
	observe(s)
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM keeper_alerts WHERE scope=? AND resolved_at=0 AND kind<>'recovered'", s.scope).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unknown resolved: %d %v", count, err)
	}
	s.known = true
	observe(s)
	observe(s)
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM keeper_alerts WHERE scope=?", s.scope).Scan(&count); err != nil || count != 2 {
		t.Fatalf("recovery count %d %v", count, err)
	}
	if err := a.deliverHealth(ctx, dry); err != nil || calls != 2 {
		t.Fatalf("recovery delivery: calls=%d err=%v", calls, err)
	}
	s.active = true
	observe(s)
	t.Setenv("CPA_HELPER_ALERT_BUSINESS_ENABLED", "false")
	if err := a.deliverHealth(ctx, dry); err != nil || calls != 2 {
		t.Fatalf("disabled business sent: calls=%d err=%v", calls, err)
	}
}

func TestBusinessUsageReadsStoredRows(t *testing.T) {
	a := newQuotaTestApp(t)
	ctx := context.Background()
	now := time.Now()
	for i := 0; i < 36; i++ {
		p, failed := "good", false
		if i < 6 {
			p, failed = "bad", true
		}
		if _, err := a.db.ExecContext(ctx, "INSERT INTO usage_records(created_at,timestamp,dedupe_key,provider,failed,ttft_ms,raw_json) VALUES (?,?,?,?,?,?,'{}')", dbTime(now.Add(-time.Minute)), dbTime(now.Add(-time.Minute)), fmt.Sprint("business-test-", i), p, failed, 100); err != nil {
			t.Fatal(err)
		}
	}
	ss, err := a.businessUsageSignals(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var global, local bool
	for _, s := range ss {
		if s.scope == businessScope("failure-rate", "gateway") {
			global = s.active
		}
		if s.scope == businessScope("failure-rate", "provider:bad") {
			local = s.active && s.known
		}
	}
	if global || !local {
		t.Fatalf("localized failure not identified: %+v", ss)
	}
	names, err := a.businessAlertNames(ctx)
	if err != nil || names[businessScope("failure-rate", "provider:bad")] != "bad" {
		t.Fatal("private display label missing", err)
	}
}

func TestBusinessQualityReadsOnlyScheduledCurrentPolicy(t *testing.T) {
	a := newQuotaTestApp(t)
	ctx := context.Background()
	now := time.Now()
	p := qualityPolicy{Enabled: true, Models: []string{"test-model"}, Fingerprint: true, Ability: true, Version: 3}
	raw, _ := json.Marshal(p)
	if _, err := a.db.ExecContext(ctx, "INSERT INTO codex_health(auth_name,scope,settings,state_json,updated_at) VALUES (?,?,?,?,?)", "private.json", "scope-test", string(raw), "{}", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		cycle          int64
		source, status string
		version        int64
		verdict        string
	}{
		{10, "scheduled", "degraded", 3, "bad"}, {-20, "manual", "healthy", 3, "ok"}, {30, "scheduled", "healthy", 2, "ok"},
	} {
		at := now.Add(-time.Minute).UnixMilli() + v.cycle
		r := qualityReport{Version: v.version, Samples: []qualitySample{{Kind: "fingerprint", Verdict: v.verdict, Candidate: "other"}, {Kind: "fingerprint", Verdict: v.verdict, Candidate: "other"}}}
		b, _ := json.Marshal(r)
		if _, err := a.db.ExecContext(ctx, "INSERT INTO codex_quality_runs(id,scope,auth_name,cycle,source,started_at,finished_at,status) VALUES (?,?,?,?,?,?,?,?)", fmt.Sprint(v.cycle), "scope-test", "private.json", v.cycle, v.source, at-10, at, v.status); err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.ExecContext(ctx, "INSERT INTO codex_checks(scope,model,cycle,started_at,finished_at,calls,report) VALUES (?,?,?,?,?,?,?)", "scope-test", "test-model", v.cycle, at-10, at, 2, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	ss, err := a.businessQualitySignals(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range ss {
		if s.scope == businessScope("quality-fingerprint", "scope-test", "test-model") && s.active && s.known {
			found = true
		}
	}
	if !found {
		t.Fatalf("scheduled anomaly was overwritten: %+v", ss)
	}
}

func TestBusinessEmailTestRateLimit(t *testing.T) {
	a := newQuotaTestApp(t)
	ctx := context.Background()
	calls := 0
	a.health.mailTestSender = func(_ context.Context, message string) error {
		calls++
		if !strings.Contains(message, "测试") || strings.Contains(message, "private") {
			t.Fatal("unsafe test content")
		}
		return nil
	}
	if err := a.sendHealthTestMail(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.sendHealthTestMail(ctx); err == nil || calls != 1 {
		t.Fatalf("duplicate test mail: calls=%d err=%v", calls, err)
	}
}

func TestPostgresBusinessAlerts(t *testing.T) {
	for name, fn := range map[string]func(*testing.T){
		"usage":    TestBusinessUsageReadsStoredRows,
		"quality":  TestBusinessQualityReadsOnlyScheduledCurrentPolicy,
		"delivery": TestBusinessAlertTransitionsAndDryRunDelivery,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CPA_HELPER_DATABASE_URL", isolatedPostgres(t))
			fn(t)
		})
	}
}
