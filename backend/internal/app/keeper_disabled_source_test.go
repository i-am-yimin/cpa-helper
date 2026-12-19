package app

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestKeeperDisableOwnershipAndDiagnostics(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			if engine == "postgres" {
				t.Setenv("CPA_HELPER_DATABASE_URL", isolatedPostgres(t))
			}
			ctx := context.Background()
			a := newQuotaTestApp(t)
			const manual, automatic, unknown = "manual.json", "automatic.json", "unknown.json"
			cpa := newKeeperRecoveryTestCPA(t, map[string]map[string]any{
				manual:    keeperRecoveryAuthDetail(manual, false),
				automatic: keeperRecoveryAuthDetail(automatic, false),
				unknown:   keeperRecoveryAuthDetail(unknown, true),
			}, map[string]int{manual: 401, automatic: 401, unknown: 401})
			defer cpa.Close()
			configureKeeperTestCPA(t, a, cpa.URL(), func(cfg *AppConfig) { cfg.CodexKeeper.DryRun = false })
			cfg, err := a.loadConfig(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.setKeeperAccountDisabled(ctx, manual, true); err != nil {
				t.Fatal(err)
			}
			if st, err := a.getKeeperState(ctx, manual); err != nil || !st.Disabled || st.LastCheckedAt != nil {
				t.Fatalf("disable before inspection: %+v %v", st, err)
			}
			check := func(name, source string, code int, disabled bool) {
				t.Helper()
				accounts, degraded, err := a.listKeeperCredentials(ctx, cfg)
				if err != nil || degraded {
					t.Fatalf("credentials: %v, degraded %t", err, degraded)
				}
				if err := a.attachKeeperDisabledSources(ctx, accounts); err != nil {
					t.Fatal(err)
				}
				for _, item := range a.keeperAccountResponses(accounts, nil) {
					if item.Name != name {
						continue
					}
					if item.Disabled != disabled || item.DisabledSource != source || (code != 0 && (item.LastStatusCode == nil || *item.LastStatusCode != code)) {
						t.Fatalf("%s: disabled=%t source=%q code=%v", name, item.Disabled, item.DisabledSource, item.LastStatusCode)
					}
					return
				}
				t.Fatalf("missing %s", name)
			}
			check(manual, "manual", 0, true)
			for _, name := range []string{manual, automatic, unknown} {
				a.processKeeperAuth(ctx, cfg, map[string]any{"name": name}, func(string) {}, true)
			}
			check(manual, "manual", http.StatusUnauthorized, true)
			check(automatic, "automatic", http.StatusUnauthorized, true)
			check(unknown, "", http.StatusUnauthorized, true)
			a.processKeeperAuth(ctx, cfg, map[string]any{"name": manual}, func(string) {}, false)
			check(manual, "manual", 401, true)
			cpa.mu.Lock()
			for name := range cpa.usageStatuses {
				cpa.usageStatuses[name] = 200
			}
			cpa.mu.Unlock()
			for _, name := range []string{manual, automatic, unknown} {
				a.processKeeperAuth(ctx, cfg, map[string]any{"name": name}, func(string) {}, true)
			}
			check(manual, "manual", 200, true)
			check(automatic, "", 200, false)
			check(unknown, "", 200, true)
			if cpa.statusPatchCount(manual, false) != 0 || cpa.statusPatchCount(unknown, false) != 0 || cpa.statusPatchCount(automatic, false) != 1 {
				t.Fatal("only the confirmed automatic disable can be released")
			}
			if err := a.upsertKeeperState(ctx, keeperAccountResult{Name: manual, Result: "network_error", CheckedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			check(manual, "manual", 0, true)
		})
	}
}

func TestKeeperDisabledSourcesRemainSeparate(t *testing.T) {
	a := newQuotaTestApp(t)
	ctx := context.Background()
	if err := a.recordKeeperDisabledSource(ctx, "a.json", "claude", "manual"); err != nil {
		t.Fatal(err)
	}
	items := []keeperAccount{{Name: "a.json", Provider: "claude", Disabled: true}}
	if err := a.attachKeeperDisabledSources(ctx, items); err != nil || items[0].DisabledSource != "manual" {
		t.Fatalf("%+v %v", items, err)
	}
	if got := keeperAccountDisabledSource(keeperAccount{Disabled: true}, &codexQuotaPolicy{Paused: true}); got != "quota" {
		t.Fatalf("pause: %s", got)
	}
	if got := keeperAccountDisabledSource(keeperAccount{Disabled: true}, &codexQuotaPolicy{Paused: true, ManualDisabled: true}); got != "manual" {
		t.Fatalf("manual and quota: %s", got)
	}
	if got := keeperAccountDisabledSource(keeperAccount{Disabled: false, DisabledSource: "automatic"}, nil); got != "" {
		t.Fatalf("enabled: %s", got)
	}
	if err := a.recordKeeperDisabledSource(ctx, "a.json", "claude", ""); err != nil {
		t.Fatal(err)
	}
	items[0].DisabledSource = ""
	if err := a.attachKeeperDisabledSources(ctx, items); err != nil || items[0].DisabledSource != "" {
		t.Fatalf("re-enabled: %+v %v", items, err)
	}
}
