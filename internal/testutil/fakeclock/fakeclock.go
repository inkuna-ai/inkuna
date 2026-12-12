// Package fakeclock is a clock.Clock that tests control. It starts at a
// fixed instant, moves forward a nanosecond each time it is read, so IDs
// made from it stay unique and in order, and otherwise moves only when told
// to (Advance), as a fake runtime does for a stage's delay.
//
// Inkuna reads the clock from more than one goroutine, so the order of the
// reads, and with it the nanoseconds of a stamp and the IDs made from it,
// can differ from one run to the next. A run makes far fewer than a million
// reads, so its stamps and durations to the millisecond are the same on
// every run, which is what a record needs to be compared with the last.
package fakeclock

import (
	"sync"
	"time"
)

// Start is where a clock from New begins.
var Start = time.Date(2026, time.January, 1, 9, 0, 0, 0, time.UTC)

// Step is how far a clock from New moves on each read.
const Step = time.Nanosecond

// Clock is a fake clock. The zero value is not usable; call New or At.
type Clock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration
}

// New is a clock at Start that moves Step on each read.
func New() *Clock { return At(Start, Step) }

// At is a clock at start that moves step on each read. A step of zero or
// less would return one time twice, which the clock.Clock contract forbids,
// so it is a nanosecond.
func At(start time.Time, step time.Duration) *Clock {
	if step <= 0 {
		step = time.Nanosecond
	}
	return &Clock{now: start.UTC(), step: step}
}

// Now moves the clock one step and returns the time it then shows.
func (clock *Clock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(clock.step)
	return clock.now
}

// Peek is the time the clock shows, without moving it.
func (clock *Clock) Peek() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

// Advance moves the clock forward by d, as if that much time had passed
// with nothing reading it. A fake runtime calls it for a delay, so a stage
// that takes an hour takes an hour on the clock and none on the test's.
// Moving backwards is ignored, since a clock.Clock never goes back.
func (clock *Clock) Advance(d time.Duration) {
	if d <= 0 {
		return
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(d)
}
