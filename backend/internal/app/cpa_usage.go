package app

import (
	"encoding/json"
	"math"
	"strings"
)

// Keep Core's accounting evidence separately from the historical token columns.
// Existing charges are immutable; only new ingestion uses this evidence to price.
type cpaTokenBreakdown struct {
	SchemaVersion      int    `json:"schema_version"`
	Quality            string `json:"quality"`
	TotalTokens        int64  `json:"total_tokens"`
	UnclassifiedTokens int64  `json:"unclassified_tokens"`
	Input              struct {
		TotalTokens      int64 `json:"total_tokens"`
		UncachedTokens   int64 `json:"uncached_tokens"`
		CacheReadTokens  int64 `json:"cache_read_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input"`
	Output struct {
		TotalTokens        int64 `json:"total_tokens"`
		NonReasoningTokens int64 `json:"non_reasoning_tokens"`
		ReasoningTokens    int64 `json:"reasoning_tokens"`
	} `json:"output"`
}

func cpaTokenSum(values ...int64) (int64, bool) {
	var sum int64
	for _, value := range values {
		if value < 0 || value > math.MaxInt64-sum {
			return 0, false
		}
		sum += value
	}
	return sum, true
}

func (b cpaTokenBreakdown) complete() bool {
	if b.SchemaVersion != 2 || b.Quality != "complete" || b.UnclassifiedTokens != 0 {
		return false
	}
	input, inputOK := cpaTokenSum(b.Input.UncachedTokens, b.Input.CacheReadTokens, b.Input.CacheWriteTokens)
	output, outputOK := cpaTokenSum(b.Output.NonReasoningTokens, b.Output.ReasoningTokens)
	total, totalOK := cpaTokenSum(input, output)
	return inputOK && outputOK && totalOK && input == b.Input.TotalTokens && output == b.Output.TotalTokens && total == b.TotalTokens
}

// Only a response or an effective tier confirms delivery. Outbound values
// describe an attempted request and must never trigger an Ultrafast charge.
type tierEvidence struct {
	Effective    string `json:"effective_service_tier"`
	Response     string `json:"response_service_tier"`
	Request      string `json:"request_service_tier"`
	RequestCamel string `json:"requestServiceTier"`
	Legacy       string `json:"service_tier"`
	LegacyCamel  string `json:"serviceTier"`
}

func normalizedTier(tier string) string {
	return strings.ToLower(strings.TrimSpace(tier))
}

func serviceTiers(raw string) (string, string) {
	var e tierEvidence
	if json.Unmarshal([]byte(raw), &e) != nil {
		return "", ""
	}
	actual := normalizedTier(e.Effective)
	if actual == "" {
		actual = normalizedTier(e.Response)
	}
	for _, tier := range []string{e.Request, e.RequestCamel, e.Legacy, e.LegacyCamel} {
		if v := normalizedTier(tier); v != "" {
			return v, actual
		}
	}
	return "", actual
}

func serviceBillingTier(record UsageRecord) string {
	requested := normalizedTier(valueOr(record.RequestServiceTier, ""))
	actual := normalizedTier(record.ActualServiceTier)
	if requested == "ultrafast" && actual == "ultrafast" {
		return "ultrafast"
	}
	if isFastServiceTier(&actual) && (requested == "ultrafast" || isFastServiceTier(&requested)) {
		return "fast"
	}
	// Older Core sends only the requested FAST tier. Keep its existing price.
	if isFastServiceTier(&requested) && (actual == "" || actual == "ultrafast") {
		return "fast"
	}
	return "standard"
}

func cpaAccounting(record UsageRecord) (*cpaTokenBreakdown, bool) {
	if !strings.Contains(record.RawJSON, "token_breakdown") && !strings.Contains(record.RawJSON, "accounting_version") {
		return nil, false
	}
	var metadata map[string]json.RawMessage
	if json.Unmarshal([]byte(record.RawJSON), &metadata) != nil {
		return nil, true
	}
	raw, present := metadata["token_breakdown"]
	var version int
	if value, exists := metadata["accounting_version"]; exists {
		if json.Unmarshal(value, &version) != nil || version != 2 {
			return nil, true
		}
	}
	if !present {
		return nil, version != 0
	}
	var breakdown cpaTokenBreakdown
	if json.Unmarshal(raw, &breakdown) != nil || !breakdown.complete() {
		return nil, true
	}
	return &breakdown, true
}
