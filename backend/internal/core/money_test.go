package core

import (
	"encoding/json"
	"testing"
)

func TestNanoUSDExactArithmetic(t *testing.T) {
	// Classic IEEE-754 drift: 0.1 + 0.2 != 0.3 in float64, exact in NanoUSD.
	a := NanoFromUSD(0.1)
	b := NanoFromUSD(0.2)
	sum := a + b
	if sum != NanoFromUSD(0.3) {
		t.Fatalf("got %d, want %d", sum, NanoFromUSD(0.3))
	}
	if sum.USD() != 0.3 {
		t.Fatalf("got %.10f, want 0.3", sum.USD())
	}

	// Accumulate 10,000 tiny micro-charges ($0.00001234 each) without floating-point drift.
	var total NanoUSD
	unit := NanoFromUSD(0.00001234)
	for range 10_000 {
		total += unit
	}
	if total.USD() != 0.1234 {
		t.Fatalf("10k micro charges drifted: got %.10f, want 0.1234", total.USD())
	}

	// TokenCostNano: 500_000 tokens @ $3.00 / 1M tokens = $1.50
	tc := TokenCostNano(500_000, 3.0)
	if tc.USD() != 1.5 {
		t.Fatalf("TokenCostNano = %.8f, want 1.5", tc.USD())
	}

	// MulFactor: $1.50 * 2.5 = $3.75
	if got := tc.MulFactor(2.5).USD(); got != 3.75 {
		t.Fatalf("MulFactor = %.8f, want 3.75", got)
	}

	// JSON round-trip preserves exact USD representation.
	raw, err := json.Marshal(tc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded NanoUSD
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded != tc {
		t.Fatalf("JSON roundtrip mismatch: got %d, want %d", decoded, tc)
	}
}
