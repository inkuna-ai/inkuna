package domain

import (
	"encoding/json"
	"math"
)

// How a call's figures were obtained (ADR-018). Where more than one
// applies, the weaker wins (WeakerConfidence).
const (
	// ConfidenceExact is the runtime's final figures for the call, as it
	// reported them.
	ConfidenceExact = "exact"
	// ConfidenceDerived is a resumed session's final figures less the
	// totals the session had reported before the call.
	ConfidenceDerived = "derived"
	// ConfidencePartial is the sum of the messages the model finished, for
	// a call that ended before its final figures: a floor, not a total.
	ConfidencePartial = "partial"
	// ConfidenceNone is a call whose runtime reported nothing.
	ConfidenceNone = "none"
	// ConfidenceLegacy is a call stored before confidence was recorded.
	ConfidenceLegacy = "legacy"
)

// confidenceRank orders the values from strongest to weakest. A value it
// does not know, such as an empty one, is as weak as legacy.
var confidenceRank = map[string]int{ConfidenceExact: 0, ConfidenceDerived: 1, ConfidencePartial: 2, ConfidenceNone: 3, ConfidenceLegacy: 4}

// WeakerConfidence is the weaker of two confidences.
func WeakerConfidence(left, right string) string {
	if rank(left) >= rank(right) {
		return left
	}
	return right
}

func rank(confidence string) int {
	if value, ok := confidenceRank[confidence]; ok {
		return value
	}
	return confidenceRank[ConfidenceLegacy]
}

// ValidConfidence reports whether confidence is one of the Confidence
// values.
func ValidConfidence(confidence string) bool {
	_, ok := confidenceRank[confidence]
	return ok
}

// ConfidenceCounts counts a group's calls by confidence, so a total that is
// a floor can be told from one that is not.
type ConfidenceCounts struct {
	Exact   int `json:"exact"`
	Derived int `json:"derived"`
	Partial int `json:"partial"`
	None    int `json:"none"`
	Legacy  int `json:"legacy"`
}

// Add counts one call. A call without a confidence counts as legacy.
func (counts ConfidenceCounts) Add(confidence string) ConfidenceCounts {
	switch confidence {
	case ConfidenceExact:
		counts.Exact++
	case ConfidenceDerived:
		counts.Derived++
	case ConfidencePartial:
		counts.Partial++
	case ConfidenceNone:
		counts.None++
	default:
		counts.Legacy++
	}
	return counts
}

// MicrosOfUSD converts US dollars to whole millionths of a dollar, rounding
// half to even, the one rounding a figure gets.
func MicrosOfUSD(dollars float64) int64 { return int64(math.RoundToEven(dollars * 1_000_000)) }

// MicrosOfCents converts cents to whole millionths of a dollar, rounding
// half to even. Migration 045 rounds stored cents the same way.
func MicrosOfCents(cents float64) int64 { return int64(math.RoundToEven(cents * 10_000)) }

// CentsOf is a number of millionths of a dollar in cents.
func CentsOf(micros int64) float64 { return float64(micros) / 10_000 }

// MilliOf converts premium requests to whole thousandths, rounding half to
// even.
func MilliOf(requests float64) int64 { return int64(math.RoundToEven(requests * 1_000)) }

// RequestsOf is a number of thousandths of a premium request in requests.
func RequestsOf(milli int64) float64 { return float64(milli) / 1_000 }

// MarshalJSON writes the usage with its cost and premium requests also as
// the fractions readers from before the integer units read.
func (usage Usage) MarshalJSON() ([]byte, error) {
	type plain Usage
	usage.ReportedCents, usage.PremiumRequests = CentsOf(usage.ReportedMicros), RequestsOf(usage.PremiumMilli)
	return json.Marshal(plain(usage))
}

// UnmarshalJSON reads a usage, taking its cost and premium requests from
// the fractions when it was written before the integer units, as a session
// kept by an earlier version was.
func (usage *Usage) UnmarshalJSON(data []byte) error {
	type plain Usage
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.ReportedMicros == 0 {
		decoded.ReportedMicros = MicrosOfCents(decoded.ReportedCents)
	}
	if decoded.PremiumMilli == 0 {
		decoded.PremiumMilli = MilliOf(decoded.PremiumRequests)
	}
	decoded.ReportedCents, decoded.PremiumRequests = 0, 0
	*usage = Usage(decoded)
	return nil
}

// MarshalJSON writes the cost with its figures also in cents.
func (cost Cost) MarshalJSON() ([]byte, error) {
	type plain Cost
	cost.Cents, cost.EstimatedCents = CentsOf(cost.Micros), CentsOf(cost.EstimatedMicros)
	return json.Marshal(plain(cost))
}

// UnmarshalJSON reads a cost, taking its figures from cents when it was
// written before the integer units, as a record queued for a usage sink by
// an earlier version was.
func (cost *Cost) UnmarshalJSON(data []byte) error {
	type plain Cost
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Micros == 0 {
		decoded.Micros = MicrosOfCents(decoded.Cents)
	}
	if decoded.EstimatedMicros == 0 {
		decoded.EstimatedMicros = MicrosOfCents(decoded.EstimatedCents)
	}
	decoded.Cents, decoded.EstimatedCents = 0, 0
	*cost = Cost(decoded)
	return nil
}

// MarshalJSON writes the sums also in cents.
func (total CostTotal) MarshalJSON() ([]byte, error) {
	type plain CostTotal
	total.ReportedCents, total.EstimatedCents = CentsOf(total.ReportedMicros), CentsOf(total.EstimatedMicros)
	return json.Marshal(plain(total))
}

// MarshalJSON writes the totals with the best and subscription sums also
// in cents.
func (totals CallTotals) MarshalJSON() ([]byte, error) {
	type plain CallTotals
	totals.BestCents, totals.SubscriptionCents = CentsOf(totals.BestMicros), CentsOf(totals.SubscriptionMicros)
	return json.Marshal(plain(totals))
}
