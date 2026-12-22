package domain

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestADollarAmountIsReadExactlyFromItsText(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]int64{
		"20": 20_000_000, "20.00": 20_000_000, "2.5": 2_500_000, "0.10": 100_000, "0.000001": 1, " 3 ": 3_000_000,
		// A float would make this 0.29999999999999998889776975.
		"0.3": 300_000, "9223372036854": 9_223_372_036_854_000_000, "9223372036854.775807": math.MaxInt64,
	} {
		if got, err := ParseUSD(text); err != nil || got != want {
			t.Errorf("ParseUSD(%q) = %d, %v; want %d", text, got, err, want)
		}
	}
	for text, says := range map[string]string{
		"": "not an amount", "0": "above zero", "0.000000": "above zero", "-1": "not an amount", "1e3": "not an amount", ".5": "not an amount",
		"5.": "not an amount", "1.2.3": "not an amount", "$5": "not an amount", "0.0000001": "decimal places", "9223372036855": "too large", "9223372036854.775808": "too large",
	} {
		if _, err := ParseUSD(text); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("ParseUSD(%q) err = %v, want one saying %q", text, err, says)
		}
	}
}

func TestADollarAmountIsWrittenSoItReadsBack(t *testing.T) {
	t.Parallel()
	for micros, want := range map[int64]string{
		20_000_000: "20.00", 2_500_000: "2.50", 1: "0.000001", 123_456_789: "123.456789", 0: "0.00", -1_500_000: "-1.50",
		math.MaxInt64: "9223372036854.775807", math.MinInt64: "-9223372036854.775808",
	} {
		if got := FormatUSD(micros); got != want {
			t.Errorf("FormatUSD(%d) = %q, want %q", micros, got, want)
		}
		if micros > 0 {
			if back, err := ParseUSD(FormatUSD(micros)); err != nil || back != micros {
				t.Errorf("ParseUSD(FormatUSD(%d)) = %d, %v", micros, back, err)
			}
		}
	}
}

// A limit is reached at its maximum, and the first one reached is named in
// a fixed order, so two reached together are reported the same way each
// time.
func TestALimitIsReachedAtItsMaximumInAFixedOrder(t *testing.T) {
	t.Parallel()
	limits := RunLimits{ActiveTime: time.Hour, Calls: 10, CostMicros: 5_000_000}
	for name, test := range map[string]struct {
		use  RunUse
		want *LimitReached
	}{
		"under every limit": {RunUse{Active: 59 * time.Minute, Calls: 9, CostMicros: 4_999_999}, nil},
		"at the call limit": {RunUse{Calls: 10}, &LimitReached{Name: LimitCalls, Max: 10, Used: 10}},
		"at the cost limit, a floor": {RunUse{CostMicros: 5_000_000, Unpriced: 2},
			&LimitReached{Name: LimitCost, Max: 5_000_000, Used: 5_000_000, Unpriced: 2}},
		"every limit at once": {RunUse{Active: 2 * time.Hour, Calls: 11, CostMicros: 9_000_000},
			&LimitReached{Name: LimitActiveTime, Max: time.Hour.Milliseconds(), Used: (2 * time.Hour).Milliseconds()}},
		"unpriced calls alone": {RunUse{Unpriced: 50}, nil},
	} {
		if got := limits.Reached(test.use); (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
			t.Errorf("%s: Reached = %+v, want %+v", name, got, test.want)
		}
	}
	if got := (RunLimits{}).Reached(RunUse{Active: time.Hour, Calls: 1000, CostMicros: 1}); got != nil {
		t.Fatalf("no limits reached %+v", got)
	}
}

func TestALimitsMessageNamesItAndNeverShowsAnUnknownCostAsNone(t *testing.T) {
	t.Parallel()
	for reached, want := range map[LimitReached]string{
		{Name: LimitActiveTime, Max: 4 * 3_600_000, Used: 4*3_600_000 + 1_400}: "active time limit of 4h0m0s, after 4h0m1s of work",
		{Name: LimitCalls, Max: 400, Used: 400}:                                "limit of 400 model calls",
		{Name: LimitCost, Max: 20_000_000, Used: 20_410_000}:                   "cost limit of $20.00: its calls cost $20.41",
		{Name: LimitCost, Max: 20_000_000, Used: 20_410_000, Unpriced: 1}:      "its calls cost at least $20.41, as 1 call has no known cost",
		{Name: LimitCost, Max: 20_000_000, Used: 20_000_000, Unpriced: 3}:      "its calls cost at least $20.00, as 3 calls have no known cost",
	} {
		if got := reached.Message(); !strings.Contains(got, want) {
			t.Errorf("%+v says %q, want it to say %q", reached, got, want)
		}
	}
}
