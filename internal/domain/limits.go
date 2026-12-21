package domain

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// RunLimits are the limits on one run as a whole (ADR-021). A zero field is
// no limit. A run takes them from inkuna.yaml when it starts and each time
// it resumes, and stores them with itself.
type RunLimits struct {
	// ActiveTime bounds the run's active time: its working time, without
	// waits for a person or time Inkuna is not running.
	ActiveTime time.Duration
	// Calls bounds the model calls started for the run.
	Calls int
	// CostMicros bounds the run's reported and estimated cost, in
	// millionths of a US dollar.
	CostMicros int64
}

// IsZero reports whether no limit is set.
func (limits RunLimits) IsZero() bool { return limits == RunLimits{} }

// usdPlaces is the most decimal places a dollar amount may have: one
// millionth of a dollar is the unit every cost is kept in.
const usdPlaces = 6

// ParseUSD reads a dollar amount above zero, such as "20" or "2.50", from
// its text into millionths of a dollar. It never goes through a float, so
// what is written is exactly what is kept.
func ParseUSD(text string) (int64, error) {
	text = strings.TrimSpace(text)
	whole, fraction, dotted := strings.Cut(text, ".")
	if whole == "" || !digits(whole) || (dotted && !digits(fraction)) {
		return 0, fmt.Errorf("%q is not an amount in US dollars, such as 20 or 2.50", text)
	}
	if len(fraction) > usdPlaces {
		return 0, fmt.Errorf("%q has more than %d decimal places", text, usdPlaces)
	}
	var part int64
	if fraction != "" {
		part, _ = strconv.ParseInt(fraction+strings.Repeat("0", usdPlaces-len(fraction)), 10, 64)
	}
	dollars, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || dollars > math.MaxInt64/1_000_000 || (dollars == math.MaxInt64/1_000_000 && part > math.MaxInt64%1_000_000) {
		return 0, fmt.Errorf("%q is too large", text)
	}
	micros := dollars*1_000_000 + part
	if micros <= 0 {
		return 0, errors.New("an amount must be above zero")
	}
	return micros, nil
}

// FormatUSD writes millionths of a dollar as dollars, with two decimal
// places and more only where the amount has them, so ParseUSD reads back
// what it was given.
func FormatUSD(micros int64) string {
	sign, magnitude := "", uint64(micros)
	if micros < 0 {
		// Negated in uint64, where the most negative amount has a magnitude.
		sign, magnitude = "-", -uint64(micros)
	}
	fraction := strings.TrimRight(fmt.Sprintf("%06d", magnitude%1_000_000), "0")
	for len(fraction) < 2 {
		fraction += "0"
	}
	return fmt.Sprintf("%s%d.%s", sign, magnitude/1_000_000, fraction)
}

func digits(text string) bool {
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return text != ""
}
