package app

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

const previewPageSize = 500

type previewKey struct {
	User     string `json:"user"`
	Model    string `json:"model"`
	Unpriced bool   `json:"unpriced"`
	Reason   string `json:"reason,omitempty"`
	Tier     string `json:"tier,omitempty"`
}

type previewItem struct {
	previewKey
	Count      int      `json:"count"`
	Original   *float64 `json:"original_usd"`
	Base       *float64 `json:"base_usd"`
	Multiplier *float64 `json:"multiplier"`
	Estimate   *float64 `json:"estimate_usd"`
	Delta      *float64 `json:"delta_usd"`
}

type billingPreview struct {
	Items   []previewItem `json:"items"`
	Records int           `json:"records"`
	Next    int           `json:"next"`
}

func (a *App) usageBillingPreview(w http.ResponseWriter, r *http.Request, filters UsageFilters) error {
	after := 0
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return validationError("无效的预览起点")
		}
		after = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	result, err := a.previewBilling(ctx, filters, after)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
	return nil
}

// Only retained request details carry sufficient evidence for a new estimate.
// Never call the ingestion, charging, rollup maintenance or settlement paths.
func (a *App) previewBilling(ctx context.Context, filters UsageFilters, after int) (billingPreview, error) {
	result := billingPreview{Items: []previewItem{}}
	filters = normalizedUsageFilters(filters)
	if !filters.Start.Before(*filters.End) {
		return result, validationError("结束时间必须晚于开始时间")
	}
	if filters.UserID != nil {
		user, err := a.getUser(ctx, *filters.UserID)
		if err != nil {
			return result, err
		}
		filters.UsageUsername = &user.Username
	}
	prices, err := a.priceMap(ctx)
	if err != nil {
		return result, err
	}
	where, args := usageWhere(filters)
	args = append(args, after, previewPageSize+1)
	rows, err := a.db.QueryContext(ctx, `SELECT id, CAST(timestamp AS TEXT), COALESCE(usage_username,''), COALESCE(provider,''), COALESCE(model,''),
        COALESCE(request_service_tier,''), COALESCE(actual_service_tier,''), failed, input_tokens, output_tokens, cached_tokens,
        cache_read_tokens, cache_creation_tokens, reasoning_tokens, total_tokens, cost_usd, unpriced, raw_json
        FROM usage_records `+where+` AND id > ? ORDER BY id LIMIT ?`, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	indexes := map[previewKey]int{}
	last := 0
	for rows.Next() {
		if result.Records == previewPageSize {
			result.Next = last
			break
		}
		var rec UsageRecord
		var stamp, user, provider, model, requested string
		if err := rows.Scan(&rec.ID, &stamp, &user, &provider, &model, &requested, &rec.ActualServiceTier, &rec.Failed, &rec.InputTokens,
			&rec.OutputTokens, &rec.CachedTokens, &rec.CacheReadTokens, &rec.CacheCreationTokens, &rec.ReasoningTokens,
			&rec.TotalTokens, &rec.CostUSD, &rec.Unpriced, &rec.RawJSON); err != nil {
			return result, err
		}
		last, result.Records = rec.ID, result.Records+1
		rec.Model, rec.Provider, rec.RequestServiceTier = &model, &provider, &requested
		if rec.ActualServiceTier == "" {
			_, rec.ActualServiceTier = serviceTiers(rec.RawJSON)
		}
		when, validTime := parseDBTime(stamp)
		rec.Timestamp = when
		price := findMatchingPrice(prices, rec.Model)
		key := previewKey{User: user, Model: model, Unpriced: rec.Unpriced, Tier: billedServiceTier(rec, price)}
		var base, estimate, multiplier float64
		switch {
		case rec.Failed:
			key.Reason = "failed"
		case !validTime || model == "":
			key.Reason = "incomplete"
		case price == nil || (billingUnitForModel(model) == modelBillingUnitRequest && price.RequestUSD == nil):
			key.Reason = "no_price"
		default:
			var missing bool
			base, estimate, multiplier, missing = calculateRecordPricing(rec, prices)
			if missing {
				key.Reason = "incomplete"
			}
			if billingUnitForModel(model) == modelBillingUnitToken && rec.InputTokens == 0 && rec.OutputTokens == 0 && rec.CacheReadTokens == 0 && rec.CacheCreationTokens == 0 {
				if b, _ := cpaAccounting(rec); b == nil || b.TotalTokens == 0 {
					key.Reason = "incomplete"
				}
			}
		}
		i, exists := indexes[key]
		if !exists {
			i = len(result.Items)
			indexes[key] = i
			result.Items = append(result.Items, previewItem{previewKey: key})
		}
		item := &result.Items[i]
		item.Count++
		if !rec.Unpriced {
			item.Original = previewAdd(item.Original, rec.CostUSD)
		}
		if key.Reason == "" {
			item.Base = previewAdd(item.Base, base)
			item.Estimate = previewAdd(item.Estimate, estimate)
			item.Multiplier = &multiplier
			if item.Original != nil {
				delta := mathRound(*item.Estimate-*item.Original, 8)
				item.Delta = &delta
			}
		}
	}
	return result, rows.Err()
}

func previewAdd(total *float64, value float64) *float64 {
	if total != nil {
		value += *total
	}
	rounded := mathRound(value, 8)
	return &rounded
}
