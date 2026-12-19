package app

import (
	"testing"
	"time"
)

func TestObservabilityKeySeparatesScopesAndFilters(t *testing.T) {
	failed, again := false, false
	scope := usageAccessScope{Username: "one", UserID: 7}
	f := UsageFilters{Failed: &failed}
	want := usageObservabilityCacheKey(scope, f)
	f.Failed = &again
	if usageObservabilityCacheKey(scope, f) != want {
		t.Fatal("cache key depends on pointer")
	}
	again = true
	if usageObservabilityCacheKey(scope, f) == want {
		t.Fatal("result filter ignored")
	}
	again = false
	scope.IsAdmin = true
	if usageObservabilityCacheKey(scope, f) == want {
		t.Fatal("scope ignored")
	}
}

func TestObservabilityRejectsInconsistentTimings(t *testing.T) {
	acc := newUsageObservabilityAccumulator()
	early, first, total, late := 1.0, 2.0, 3.0, 4.0
	acc.add(usageObservabilityRow{timestamp: time.Now(), latencyMS: &total, claude: true, cacheReadTokens: 7, inputTokens: 2, cacheCreationTokens: 1},
		usageObservabilityMetadata{TimingVersion: 1, TTFBMS: &first, TTFTMS: &early, TTFAMS: &late})
	if len(acc.firstAll) != 0 || acc.cache.InputTokens != 10 || acc.cache.CacheReadTokens != 7 {
		t.Fatalf("inconsistent sample: %+v", acc)
	}
}
