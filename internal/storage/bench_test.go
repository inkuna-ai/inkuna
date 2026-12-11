package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/seeded"
)

// BenchmarkMigrateAFreshDatabase opens a new database, which applies every
// migration, as the app does on its first start.
func BenchmarkMigrateAFreshDatabase(b *testing.B) {
	directory := b.TempDir()
	b.ReportAllocs()
	created := 0
	for b.Loop() {
		created++
		store, err := Open(filepath.Join(directory, fmt.Sprintf("%d.db", created)))
		if err != nil {
			b.Fatal(err)
		}
		if err := store.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

// benchmarkEvents are count events of one step run with seeded kinds,
// summaries, and payloads, shaped like a worker's timeline.
func benchmarkEvents(runID string, count int) []domain.RunEvent {
	random := seeded.Rand()
	kinds := []domain.EventKind{domain.EventMessage, domain.EventTool, domain.EventTool, domain.EventFile, domain.EventUsage, domain.EventLifecycle}
	vocabulary := []string{"read", "the", "rules", "plan", "stage", "worktree", "commit", "handoff", "test", "passes", "internal/storage/store.go", "go", "fixed"}
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	events := make([]domain.RunEvent, count)
	for index := range events {
		events[index] = domain.RunEvent{
			Version: 1, RunID: runID, Sequence: int64(index + 1), Timestamp: at.Add(time.Duration(index) * time.Second),
			Kind:    kinds[random.IntN(len(kinds))],
			Summary: strings.Join(seeded.Words(random, vocabulary, 4+random.IntN(12)), " "),
			Payload: map[string]any{"tool": vocabulary[random.IntN(len(vocabulary))], "detail": strings.Join(seeded.Words(random, vocabulary, 24), " ")},
		}
	}
	return events
}

// BenchmarkAppendEvent stores one event of a step run's timeline, as each
// event a worker reports is stored.
func BenchmarkAppendEvent(b *testing.B) {
	store, spec := roundsStore(b)
	ctx := context.Background()
	if err := store.StartRun(ctx, "run-1-implement", "run-1", spec.ID, "implement", 1, domain.RuntimeClaude, ""); err != nil {
		b.Fatal(err)
	}
	// The loop cycles through the seeded events, each stored under the next
	// sequence, so a longer -benchtime never runs out of them.
	events := benchmarkEvents("run-1-implement", 1_000)
	b.ReportAllocs()
	var sequence int64
	for b.Loop() {
		event := events[sequence%int64(len(events))]
		sequence++
		event.Sequence = sequence
		if err := store.AppendEvent(ctx, event); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkLoadRoundEvents loads the last 500 of a round's 2,000 events,
// as the run view does when it opens a round.
func BenchmarkLoadRoundEvents(b *testing.B) {
	store, spec := roundsStore(b)
	ctx := context.Background()
	if err := store.StartRun(ctx, "run-1-implement", "run-1", spec.ID, "implement", 1, domain.RuntimeClaude, ""); err != nil {
		b.Fatal(err)
	}
	for _, event := range benchmarkEvents("run-1-implement", 2_000) {
		if err := store.AppendEvent(ctx, event); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		events, hidden, err := store.RoundEvents(ctx, "run-1", 1, 500)
		if err != nil || len(events) != 500 || hidden != 1_500 {
			b.Fatalf("got %d events, %d hidden, %v; want 500 and 1500", len(events), hidden, err)
		}
	}
}
