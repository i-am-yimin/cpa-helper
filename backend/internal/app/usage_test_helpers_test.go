package app

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Test-only reference aggregators moved out of production usage.go to keep production lean
// while preserving full equivalence verification in usage_aggregate_internal_test.go.

func usageSummaryFromRecords(filters UsageFilters, records []UsageRecord, prices map[[2]string]ModelPrice) map[string]any {
	failed := 0
	input, output, cached, reasoning, total := 0, 0, 0, 0, 0
	cacheHit := 0
	zeroToken := 0
	estimated := 0.0
	unpriced := 0
	ttftTotal := 0.0
	ttftCount := 0
	for _, record := range records {
		if record.Failed {
			failed++
		}
		input += usageAggregateInputTokens(record)
		output += record.OutputTokens
		cached += record.CachedTokens
		cacheHit += usageCacheHitTokens(record)
		reasoning += record.ReasoningTokens
		recordTotal := usageAggregateTotalTokens(record)
		total += recordTotal
		if recordTotal == 0 {
			zeroToken++
		}
		amount, isUnpriced := recordCost(record, prices)
		estimated = mathRound(estimated+amount, 8)
		if isUnpriced {
			unpriced++
		}
		if record.TTFTMS != nil && *record.TTFTMS > 0 {
			ttftTotal += *record.TTFTMS
			ttftCount++
		}
	}
	if filters.Start == nil || filters.End == nil {
		start, end := defaultTodayRange()
		filters.Start = &start
		filters.End = &end
	}
	return map[string]any{
		"start":              usageAPITimePtr(filters.Start),
		"end":                usageAPITimePtr(filters.End),
		"total_records":      len(records),
		"failed_records":     failed,
		"success_records":    len(records) - failed,
		"input_tokens":       input,
		"output_tokens":      output,
		"cached_tokens":      cached,
		"cache_hit_tokens":   cacheHit,
		"reasoning_tokens":   reasoning,
		"total_tokens":       total,
		"zero_token_records": zeroToken,
		"estimated_cost_usd": estimated,
		"unpriced_records":   unpriced,
		"average_ttft_ms":    averageTTFTMS(ttftTotal, ttftCount),
	}
}

func trendPointsFromRecords(filters UsageFilters, records []UsageRecord, prices map[[2]string]ModelPrice) []map[string]any {
	buckets := map[string][]UsageRecord{}
	duration := 24 * time.Hour
	if filters.Start != nil && filters.End != nil {
		duration = filters.End.Sub(*filters.Start)
	}
	for _, record := range records {
		timestamp := record.Timestamp.In(appTimeLocation)
		bucket := timestamp.Format("2006-01-02")
		if duration <= 48*time.Hour {
			bucket = timestamp.Format("2006-01-02 15:00")
		}
		buckets[bucket] = append(buckets[bucket], record)
	}
	keys := make([]string, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	points := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		group := buckets[key]
		failed, tokens, cost := 0, 0, 0.0
		for _, record := range group {
			if record.Failed {
				failed++
			}
			tokens += usageAggregateTotalTokens(record)
			amount, _ := recordCost(record, prices)
			cost = mathRound(cost+amount, 8)
		}
		points = append(points, map[string]any{
			"bucket":             key,
			"records":            len(group),
			"failed_records":     failed,
			"total_tokens":       tokens,
			"estimated_cost_usd": cost,
		})
	}
	return points
}

func rankingFromRecords(records []UsageRecord, prices map[[2]string]ModelPrice, groupBy string, users map[string]userInfo) map[string]any {
	grouped := map[string][]UsageRecord{}
	labels := map[string]string{}
	userIDs := map[string]*int{}
	descriptions := map[string]*string{}
	for _, record := range records {
		key := ""
		label := ""
		switch groupBy {
		case "model":
			provider := valueOr(record.Provider, "unknown")
			model := valueOr(record.Model, "unknown")
			key = provider + "::" + model
			label = provider + " / " + model
		case "user":
			if record.UsageUsername == nil {
				continue
			}
			info, ok := users[*record.UsageUsername]
			if !ok {
				key = *record.UsageUsername
				label = *record.UsageUsername
			} else {
				key = strconv.Itoa(info.ID)
				label = info.Name
				id := info.ID
				userIDs[key] = &id
			}
		default:
			description := ""
			if record.APIKeyDescription != nil {
				description = strings.TrimSpace(*record.APIKeyDescription)
			}
			key = description
			if key == "" {
				key = "unlabeled"
				label = "未设置 KEY 描述"
			} else {
				label = description
				value := description
				descriptions[key] = &value
			}
		}
		grouped[key] = append(grouped[key], record)
		labels[key] = label
	}
	items := make([]map[string]any, 0, len(grouped))
	for key, group := range grouped {
		failed, tokens, cost := 0, 0, 0.0
		for _, record := range group {
			if record.Failed {
				failed++
			}
			tokens += usageAggregateTotalTokens(record)
			amount, _ := recordCost(record, prices)
			cost = mathRound(cost+amount, 8)
		}
		items = append(items, rankingItem(key, labels[key], len(group), failed, tokens, cost, userIDs[key], descriptions[key]))
	}
	sort.Slice(items, func(i, j int) bool {
		leftTokens := items[i]["total_tokens"].(int)
		rightTokens := items[j]["total_tokens"].(int)
		if leftTokens == rightTokens {
			return items[i]["records"].(int) > items[j]["records"].(int)
		}
		return leftTokens > rightTokens
	})
	if len(items) > 20 {
		items = items[:20]
	}
	return map[string]any{"group_by": groupBy, "items": items}
}

func distributionsFromRecords(records []UsageRecord, prices map[[2]string]ModelPrice) map[string]any {
	return map[string]any{
		"providers": distributionItems(records, prices, func(record UsageRecord) string { return valueOr(record.Provider, "unknown") }),
		"models":    distributionItems(records, prices, func(record UsageRecord) string { return valueOr(record.Model, "unknown") }),
		"endpoints": distributionItems(records, prices, func(record UsageRecord) string { return valueOr(record.Endpoint, "unknown") }),
	}
}

func distributionItems(records []UsageRecord, prices map[[2]string]ModelPrice, keyFn func(UsageRecord) string) []map[string]any {
	grouped := map[string][]UsageRecord{}
	for _, record := range records {
		key := keyFn(record)
		grouped[key] = append(grouped[key], record)
	}
	items := make([]map[string]any, 0, len(grouped))
	for key, group := range grouped {
		tokens, cost := 0, 0.0
		for _, record := range group {
			tokens += usageAggregateTotalTokens(record)
			amount, _ := recordCost(record, prices)
			cost = mathRound(cost+amount, 8)
		}
		items = append(items, map[string]any{
			"key":                key,
			"label":              key,
			"records":            len(group),
			"total_tokens":       tokens,
			"estimated_cost_usd": cost,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["records"].(int) > items[j]["records"].(int) })
	if len(items) > 20 {
		items = items[:20]
	}
	return items
}
