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

// The names of a run's limits, as inkuna.yaml's keys and run.limited name
// them. The set is open: a later limit adds a name.
const (
	LimitActiveTime = "activeTime"
	LimitCalls      = "calls"
	LimitCost       = "cost"
)

// RunUse is what a run has used of its limits so far, across its rounds.
type RunUse struct {
	// Active is the run's active time.
	Active time.Duration
	// Calls is how many model calls were started for it.
	Calls int
	// CostMicros is what its calls that were priced cost, reported or
	// estimated. With any Unpriced it is a floor.
	CostMicros int64
	// Unpriced is how many of its calls that ended have no known cost.
	Unpriced int
}

// LimitReached is a limit a run reached: its name, its maximum, and what
// the run had used, in the limit's unit (milliseconds, calls, or µUSD).
// Unpriced is set only for cost: the calls whose cost is not in Used.
type LimitReached struct {
	Name     string `json:"name"`
	Max      int64  `json:"max"`
	Used     int64  `json:"used"`
	Unpriced int    `json:"unpriced,omitempty"`
}

// Reached is the first of limits that use has reached, in the order
// active time, calls, cost, or nil when it has reached none. A limit is
// reached at its maximum, not only past it: a run at 400 of 400 calls may
// start no more.
func (limits RunLimits) Reached(use RunUse) *LimitReached {
	switch {
	case limits.ActiveTime > 0 && use.Active >= limits.ActiveTime:
		return &LimitReached{Name: LimitActiveTime, Max: limits.ActiveTime.Milliseconds(), Used: use.Active.Milliseconds()}
	case limits.Calls > 0 && use.Calls >= limits.Calls:
		return &LimitReached{Name: LimitCalls, Max: int64(limits.Calls), Used: int64(use.Calls)}
	case limits.CostMicros > 0 && use.CostMicros >= limits.CostMicros:
		return &LimitReached{Name: LimitCost, Max: limits.CostMicros, Used: use.CostMicros, Unpriced: use.Unpriced}
	}
	return nil
}

// Message is what a person reads of the limit: which one, its maximum, and
// what the run used, with the calls a cost could not count, so an unknown
// cost never reads as none.
func (reached LimitReached) Message() string {
	switch reached.Name {
	case LimitActiveTime:
		return fmt.Sprintf("The run reached its active time limit of %s, after %s of work", millis(reached.Max), millis(reached.Used))
	case LimitCalls:
		return fmt.Sprintf("The run reached its limit of %d model calls", reached.Max)
	case LimitCost:
		message := fmt.Sprintf("The run reached its cost limit of $%s: its calls cost $%s", FormatUSD(reached.Max), FormatUSD(reached.Used))
		switch reached.Unpriced {
		case 0:
		case 1:
			message = fmt.Sprintf("The run reached its cost limit of $%s: its calls cost at least $%s, as 1 call has no known cost", FormatUSD(reached.Max), FormatUSD(reached.Used))
		default:
			message = fmt.Sprintf("The run reached its cost limit of $%s: its calls cost at least $%s, as %d calls have no known cost", FormatUSD(reached.Max), FormatUSD(reached.Used), reached.Unpriced)
		}
		return message
	}
	return fmt.Sprintf("The run reached its %s limit of %d, having used %d", reached.Name, reached.Max, reached.Used)
}

// millis writes a whole number of milliseconds as a duration a person
// reads, to the second once it is one.
func millis(ms int64) string {
	duration := time.Duration(ms) * time.Millisecond
	if duration >= time.Second {
		duration = duration.Round(time.Second)
	}
	return duration.String()
}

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
