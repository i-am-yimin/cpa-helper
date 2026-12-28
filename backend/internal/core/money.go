package core

import (
	"encoding/json"
	"math"
)

// NanoUSD represents a US Dollar amount in fixed-point nanodollars (1 USD = 1_000_000_000 NanoUSD).
// Using integer arithmetic eliminates IEEE-754 floating-point drift across high-frequency
// micro-transactions, quota deductions, and rollup aggregations while remaining 100% JSON compatible.
type NanoUSD int64

const (
	NanoPerUSD   int64   = 1_000_000_000
	NanoPerMicro int64   = 1_000
	nanoScaleF   float64 = 1e9
)

// NanoFromUSD converts a floating-point USD value to fixed-point NanoUSD using half-away-from-zero rounding.
func NanoFromUSD(usd float64) NanoUSD {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd == 0 {
		return 0
	}
	return NanoUSD(math.Round(usd * nanoScaleF))
}

// USD converts NanoUSD back to float64 rounded to 8 decimal places (API compatibility precision).
func (n NanoUSD) USD() float64 {
	if n == 0 {
		return 0
	}
	return math.Round((float64(n)/nanoScaleF)*1e8) / 1e8
}

// ClampNonNegative returns 0 if n < 0, otherwise n.
func (n NanoUSD) ClampNonNegative() NanoUSD {
	if n < 0 {
		return 0
	}
	return n
}

// MinNano returns the smaller of a and b.
func MinNano(a, b NanoUSD) NanoUSD {
	if a < b {
		return a
	}
	return b
}

// MulFactor multiplies a NanoUSD amount by a floating-point multiplier (e.g. quota/tier multiplier)
// and rounds deterministically to the nearest nanodollar.
func (n NanoUSD) MulFactor(factor float64) NanoUSD {
	if n == 0 || math.IsNaN(factor) || math.IsInf(factor, 0) || factor == 0 {
		return 0
	}
	return NanoUSD(math.Round(float64(n) * factor))
}

// TokenCostNano computes token cost in NanoUSD from token count and USD-per-million rate.
// tokens * (usdPerMillion / 1_000_000) * 1e9 = tokens * usdPerMillion * 1000.
func TokenCostNano(tokens int64, usdPerMillion float64) NanoUSD {
	if tokens <= 0 || math.IsNaN(usdPerMillion) || math.IsInf(usdPerMillion, 0) || usdPerMillion <= 0 {
		return 0
	}
	return NanoUSD(math.Round(float64(tokens) * usdPerMillion * float64(NanoPerMicro)))
}

// MarshalJSON encodes NanoUSD as a standard JSON USD number rounded to 8 decimal places.
func (n NanoUSD) MarshalJSON() ([]byte, error) {
	return json.Marshal(n.USD())
}

// UnmarshalJSON decodes a standard JSON USD number into NanoUSD.
func (n *NanoUSD) UnmarshalJSON(data []byte) error {
	var v float64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*n = NanoFromUSD(v)
	return nil
}
