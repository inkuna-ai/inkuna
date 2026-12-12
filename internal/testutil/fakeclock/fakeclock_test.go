package fakeclock

import (
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/clock"
)

var _ clock.Clock = (*Clock)(nil)

func TestEachReadMovesTheClockOneStep(t *testing.T) {
	fake := New()
	for index := 1; index <= 3; index++ {
		if got, want := fake.Now(), Start.Add(time.Duration(index)*Step); !got.Equal(want) {
			t.Fatalf("read %d = %v, want %v", index, got, want)
		}
	}
	if got, want := fake.Peek(), Start.Add(3*Step); !got.Equal(want) {
		t.Fatalf("Peek = %v, want %v", got, want)
	}
}

func TestAdvanceMovesTheClockWithoutAReadAndNeverBack(t *testing.T) {
	fake := At(time.Date(2026, 3, 1, 0, 0, 0, 0, time.FixedZone("east", 3600)), time.Second)
	fake.Advance(time.Hour)
	fake.Advance(-2 * time.Hour)
	// The clock started at 23:00 UTC on 28 February.
	got := fake.Now()
	if want := time.Date(2026, 3, 1, 0, 0, 1, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("Now = %v, want %v", got, want)
	}
	if got.Location() != time.UTC {
		t.Fatalf("Now is in %v, want UTC", got.Location())
	}
}

func TestAStepOfZeroStillNeverRepeats(t *testing.T) {
	fake := At(Start, 0)
	if first, second := fake.Now(), fake.Now(); !second.After(first) {
		t.Fatalf("Now went from %v to %v", first, second)
	}
}

func TestReadsAtOnceAreAllDifferent(t *testing.T) {
	fake := New()
	const readers, reads = 8, 100
	seen := make(chan time.Time, readers*reads)
	var group sync.WaitGroup
	for range readers {
		group.Go(func() {
			for range reads {
				seen <- fake.Now()
			}
		})
	}
	group.Wait()
	close(seen)
	unique := map[time.Time]bool{}
	for now := range seen {
		unique[now] = true
	}
	if len(unique) != readers*reads {
		t.Fatalf("%d reads gave %d different times", readers*reads, len(unique))
	}
}
