package app

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestDeliveredTierAndQuotaMultiplier(t *testing.T) {
	model := "gpt-test"
	m := 1.5
	price := ModelPrice{Provider: "openai", Model: model, InputUSDPerMillion: 1, FastEnabled: true, FastMultiplier: 2,
		UltraFastEnabled: true, UltraFastMultiplier: 6, QuotaMultiplier: &m, LongContextEnabled: true,
		LongContextThresholdTokens: 1000000, LongContextInputUSDPerMillion: 3, LongContextUltraFastUnsupported: true}
	prices := pricesByKey([]ModelPrice{price})
	for _, tc := range []struct {
		name, raw, tier string
		want            float64
	}{
		{"confirmed", `{"request_service_tier":"ULTRAFAST","effective_service_tier":"ultrafast"}`, "ultrafast", 6},
		{"response", `{"request_service_tier":"ultrafast","response_service_tier":"ultrafast"}`, "ultrafast", 6},
		{"fast", `{"request_service_tier":"ultrafast","response_service_tier":"priority"}`, "fast", 2},
		{"standard", `{"request_service_tier":"ultrafast","effective_service_tier":"standard","outbound_service_tier":"ultrafast"}`, "standard", 1},
		{"missing", `{"request_service_tier":"ultrafast","outbound_service_tier":"ultrafast"}`, "standard", 1},
		{"automatic", `{"effective_service_tier":"ultrafast","helper_billing_tier":"ultrafast"}`, "standard", 1},
		{"nested", `{"response":{"service_tier":"ultrafast"},"effective_service_tier":"ultrafast"}`, "standard", 1},
		{"legacy", `{"service_tier":"priority"}`, "fast", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := normalizeUsage([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			r := usageRecordFromNormalized(n)
			r.Model, r.InputTokens = &model, 1000000
			base, billed, _, missing := calculateRecordPricing(r, prices)
			if missing || base != tc.want || billed != 1.5*tc.want || billedServiceTier(r, &price) != tc.tier {
				t.Fatalf("base=%v billed=%v missing=%t tier=%s", base, billed, missing, billedServiceTier(r, &price))
			}
		})
	}
	tier := "ultrafast"
	r := UsageRecord{Model: &model, InputTokens: 2000000, RequestServiceTier: &tier, ActualServiceTier: tier}
	if got, missing := calculateRecordCost(r, prices); missing || got != 9 {
		t.Fatalf("long context %v %v", got, missing)
	}
	r.RawJSON = `{"accounting_version":2,"token_breakdown":{"quality":"partial"}}`
	if _, missing := calculateRecordCost(r, prices); !missing {
		t.Fatal("incomplete accounting must not be guessed")
	}
}

func TestNewChargesAndReadOnlyPreview(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			if engine == "postgres" {
				t.Setenv("CPA_HELPER_DATABASE_URL", isolatedPostgres(t))
			} else {
				t.Setenv("CPA_HELPER_DATABASE_URL", "")
			}
			a := newQuotaTestApp(t)
			ctx := context.Background()
			id := seedQuotaTestUser(t, a, "multiplier-user")
			limit := 100.0
			if _, err := a.updateUserQuota(ctx, id, userQuotaPayload{DailyQuotaUSD: &limit, WeeklyQuotaUSD: &limit}); err != nil {
				t.Fatal(err)
			}
			seedQuotaTestAPIKey(t, a, id, "sk-test-phase2")
			fast, ultra := 2.0, 6.0
			payload := modelPricePayload{Provider: "openai", Model: "phase2-model", InputUSDPerMillion: 2, FastEnabled: true, FastMultiplier: &fast, UltraFastEnabled: true, UltraFastMultiplier: &ultra}
			price, err := a.createPrice(ctx, payload)
			if err != nil {
				t.Fatal(err)
			}
			save := func(key, model, tier, actual string) UsageRecord {
				data, _ := json.Marshal(map[string]any{"api_key": "sk-test-phase2", "provider": "openai", "model": model, "request_id": key, "input_tokens": 1000000, "request_service_tier": tier, "effective_service_tier": actual})
				record, created, err := a.saveUsageMessage(ctx, data)
				if err != nil || !created {
					t.Fatalf("save %s: created=%v %v", key, created, err)
				}
				return record
			}
			old := save("old", payload.Model, "", "")
			if old.CostUSD != 2 || old.QuotaMultiplier != 1 {
				t.Fatalf("old %v ×%v", old.CostUSD, old.QuotaMultiplier)
			}
			mult := 1.5
			payload.QuotaMultiplier = &mult
			if _, err = a.updatePrice(ctx, price.ID, payload); err != nil {
				t.Fatal(err)
			}
			next := save("next", payload.Model, "", "")
			downgraded := save("fast", payload.Model, "ultrafast", "fast")
			if next.CostUSD != 3 || next.BaseCostUSD != 2 || next.QuotaMultiplier != 1.5 || downgraded.CostUSD != 6 || downgraded.BillingServiceTier != "fast" || downgraded.ActualServiceTier != "fast" {
				t.Fatalf("wrong charges %v %v", next, downgraded)
			}
			if amount, _ := keeperRecordCost(next, nil); amount != 2 {
				t.Fatalf("keeper cost %v", amount)
			}
			unknown := save("unknown", "unknown-phase2", "", "")
			if !unknown.Unpriced {
				t.Fatal("unknown model must be unpriced")
			}
			zero := 0.0
			payload.QuotaMultiplier = &zero
			if _, err = a.updatePrice(ctx, price.ID, payload); err != nil {
				t.Fatal(err)
			}
			free := save("free", payload.Model, "ultrafast", "ultrafast")
			if free.CostUSD != 0 || free.Unpriced || free.BaseCostUSD != 12 {
				t.Fatal("free usage lost its upstream cost")
			}
			start, end := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
			filters := UsageFilters{Start: &start, End: &end, UserID: &id}
			before, err := a.getUser(ctx, id)
			if err != nil || before.QuotaDayUsedUSD != 11 || before.QuotaWeekUsedUSD != 11 {
				t.Fatalf("wrong quota %v/%v %v", before.QuotaDayUsedUSD, before.QuotaWeekUsedUSD, err)
			}
			preview, err := a.previewBilling(ctx, filters, 0)
			if err != nil || preview.Records != 5 || len(preview.Items) != 4 {
				t.Fatalf("preview %+v err %v", preview, err)
			}
			if preview.Items[0].Delta == nil || *preview.Items[0].Delta != -5 || preview.Items[2].Estimate != nil || preview.Items[2].Original != nil || preview.Items[2].Reason != "no_price" {
				t.Fatal("incorrect historical comparison")
			}
			again, err := a.previewBilling(ctx, filters, 0)
			if err != nil || !reflect.DeepEqual(preview, again) {
				t.Fatal("preview not repeatable")
			}
			after, err := a.getUser(ctx, id)
			if err != nil || before.QuotaDayUsedUSD != after.QuotaDayUsedUSD || before.QuotaWeekUsedUSD != after.QuotaWeekUsedUSD {
				t.Fatal("preview changed quotas")
			}
			var sum float64
			if err := a.db.QueryRow("SELECT SUM(amount_usd) FROM user_quota_charges WHERE user_id = ?", id).Scan(&sum); err != nil || sum != 11 {
				t.Fatalf("ledger %v %v", sum, err)
			}
			for _, saved := range []UsageRecord{old, next, downgraded, unknown, free} {
				got, err := a.getUsageRecord(ctx, saved.ID)
				if err != nil || !reflect.DeepEqual(saved, got) {
					t.Fatalf("history changed: %v %v", saved.ID, err)
				}
			}
			missing := id + 123
			filters.UserID = &missing
			if _, err := a.previewBilling(ctx, filters, 0); err == nil {
				t.Fatal("missing user expanded scope")
			}
		})
	}
}
