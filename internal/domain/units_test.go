package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUnitsRoundHalfToEven(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		got  int64
		want int64
	}{
		{"half a micro rounds down to even", MicrosOfUSD(0.0000025), 2},
		{"half a micro rounds up to even", MicrosOfUSD(0.0000035), 4},
		{"Claude Code's cost", MicrosOfUSD(0.0123456789), 12346},
		{"cents", MicrosOfCents(1.25), 12500},
		{"a stored fraction of a cent", MicrosOfCents(0.00125), 12},
		{"Copilot's Haiku multiplier", MilliOf(0.33), 330},
		{"half a thousandth", MilliOf(0.0005), 0},
	} {
		if test.got != test.want {
			t.Errorf("%s: got %d, want %d", test.name, test.got, test.want)
		}
	}
	if CentsOf(12500) != 1.25 || RequestsOf(330) != 0.33 {
		t.Fatalf("fractions: %v cents, %v requests", CentsOf(12500), RequestsOf(330))
	}
}

func TestUsageAddsReasoningOnlyWhereReported(t *testing.T) {
	t.Parallel()
	reported := func(tokens int) *int { return &tokens }
	if sum := (Usage{OutputTokens: 5}).Add(Usage{OutputTokens: 7}); sum.ReasoningTokens != nil {
		t.Fatalf("neither reported reasoning, but the sum has %d", *sum.ReasoningTokens)
	}
	sum := (Usage{OutputTokens: 5, ReasoningTokens: reported(2)}).Add(Usage{OutputTokens: 7})
	if sum.ReasoningTokens == nil || *sum.ReasoningTokens != 2 || sum.OutputTokens != 12 {
		t.Fatalf("sum = %+v", sum)
	}
}

func TestUsageJSONCarriesBothUnits(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(Usage{OutputTokens: 3, ReportedMicros: 12500, PremiumMilli: 330})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"reportedMicros":12500`, `"reportedCents":1.25`, `"premiumMilli":330`, `"premiumRequests":0.33`, `"outputTokens":3`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s lacks %s", data, want)
		}
	}
	var back Usage
	if err := json.Unmarshal(data, &back); err != nil || back != (Usage{OutputTokens: 3, ReportedMicros: 12500, PremiumMilli: 330}) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
}

func TestOldJSONIsReadInIntegerUnits(t *testing.T) {
	t.Parallel()
	// A session a v0.3 build kept, and a record it queued for a usage sink,
	// carry only the fractions.
	var usage Usage
	if err := json.Unmarshal([]byte(`{"inputTokens":4,"reportedCents":1.5,"premiumRequests":0.66}`), &usage); err != nil {
		t.Fatal(err)
	}
	if usage != (Usage{InputTokens: 4, ReportedMicros: 15000, PremiumMilli: 660}) {
		t.Fatalf("usage = %+v", usage)
	}
	var cost Cost
	if err := json.Unmarshal([]byte(`{"cents":0.25,"source":"estimated","estimatedCents":0.25,"pricingVersion":1}`), &cost); err != nil {
		t.Fatal(err)
	}
	if cost != (Cost{Micros: 2500, Source: CostEstimated, EstimatedMicros: 2500, PricingVersion: 1}) {
		t.Fatalf("cost = %+v", cost)
	}
}

func TestTotalsJSONCarriesCents(t *testing.T) {
	t.Parallel()
	totals := CallTotals{Cost: CostTotal{ReportedMicros: 10000, EstimatedMicros: 2500}, BestMicros: 12500, SubscriptionMicros: 10000, Calls: 2}
	data, err := json.Marshal(totals)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"bestMicros":12500`, `"bestCents":1.25`, `"subscriptionCents":1`, `"reportedCents":1`, `"estimatedCents":0.25`, `"confidence":{`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s lacks %s", data, want)
		}
	}
}

func TestTheWeakerConfidenceWins(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ left, right, want string }{
		{ConfidenceExact, ConfidenceDerived, ConfidenceDerived},
		{ConfidencePartial, ConfidenceDerived, ConfidencePartial},
		{ConfidenceNone, ConfidencePartial, ConfidenceNone},
		{ConfidenceExact, ConfidenceExact, ConfidenceExact},
		{"", ConfidenceExact, ""},
	} {
		if got := WeakerConfidence(test.left, test.right); got != test.want {
			t.Errorf("WeakerConfidence(%q, %q) = %q, want %q", test.left, test.right, got, test.want)
		}
	}
	if ValidConfidence("") || !ValidConfidence(ConfidenceLegacy) {
		t.Fatal("only the named values are valid")
	}
}
