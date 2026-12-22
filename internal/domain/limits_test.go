package domain

import (
	"math"
	"strings"
	"testing"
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
