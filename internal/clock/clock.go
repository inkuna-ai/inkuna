// Package clock gives times that order the events of one process. The
// wall clock Go reads on Windows advances in steps of up to milliseconds,
// so two calls in a row can return the same instant: identifiers made from
// it collide, and things stamped with it cannot be told apart in order.
package clock

import (
	"sync"
	"time"
)

// Clock tells the time to everything that stamps a record, makes an ID from
// the time, or decides by it. Inkuna runs on System; a test gives the
// service, the store, and the bus a fake one (internal/testutil/fakeclock),
// so a run's records come out the same every time. A Clock must return
// times in UTC, each after the one before, as Now does.
type Clock interface {
	Now() time.Time
}

// System is the process's clock: Now.
var System Clock = system{}

type system struct{}

func (system) Now() time.Time { return Now() }

// Or is c, or System when c is nil, so a type's zero value tells the time.
func Or(c Clock) Clock {
	if c == nil {
		return System
	}
	return c
}

var (
	mu   sync.Mutex
	last time.Time
)

// Now is the current time in UTC, a nanosecond after the last time it
// returned when the clock has not moved since.
func Now() time.Time {
	mu.Lock()
	defer mu.Unlock()
	now := time.Now().UTC().Round(0)
	if !now.After(last) {
		now = last.Add(time.Nanosecond)
	}
	last = now
	return now
}
