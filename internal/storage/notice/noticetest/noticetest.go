// Package noticetest is the contract every backend of the change-notice
// store passes (docs/adr/012-engine-on-local.md). A backend's test calls
// Run with a constructor.
package noticetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/storage/notice"
)

// Backend is a notice store, with what the suite needs to drive one.
type Backend interface {
	notice.Store
	// StartRun records a new run in project, as starting one does, and
	// returns its ID; the backend writes its run.created notice with it.
	StartRun(ctx context.Context, project string) (string, error)
	// Advance moves the backend's clock on.
	Advance(by time.Duration)
}

// Run runs the contract against a fresh backend from open for each case.
func Run(t *testing.T, open func(t *testing.T) Backend) {
	t.Helper()
	for name, test := range map[string]func(*testing.T, Backend){
		"NumbersNoticesInTheOrderTheyWereWritten": numbersInOrder,
		"FiltersByProjectAndKind":                 filters,
		"AppendsANoticeOfItsOwn":                  appendsOwn,
		"ExpiresWhatItNoLongerKeeps":              expires,
		"KeepsItsPlaceOnceEverythingIsPruned":     keepsItsPlace,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, open(t))
		})
	}
}

func numbersInOrder(t *testing.T, backend Backend) {
	ctx := context.Background()
	if last, err := backend.LastNotice(ctx); err != nil || last != 0 {
		t.Fatalf("an empty log's last notice = %d %v, want 0", last, err)
	}
	var runs []string
	for _, project := range []string{"alpha", "beta", "alpha"} {
		run, err := backend.StartRun(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		runs = append(runs, run)
	}
	notices, err := backend.Notices(ctx, 0, notice.Filter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 3 {
		t.Fatalf("notices = %+v, want one per run", notices)
	}
	for index, got := range notices {
		if got.Kind != notice.RunCreated || got.Run != runs[index] || got.Time.IsZero() || (index > 0 && got.Sequence <= notices[index-1].Sequence) {
			t.Fatalf("notice %d = %+v, want run.created of %s after the one before", index, got, runs[index])
		}
	}
	last, err := backend.LastNotice(ctx)
	if err != nil || last != notices[2].Sequence {
		t.Fatalf("last notice = %d %v, want %d", last, err, notices[2].Sequence)
	}
	after, err := backend.Notices(ctx, notices[0].Sequence, notice.Filter{}, 1)
	if err != nil || len(after) != 1 || after[0].Run != runs[1] {
		t.Fatalf("one after the first = %+v %v, want the second", after, err)
	}
}

func filters(t *testing.T, backend Backend) {
	ctx := context.Background()
	for _, project := range []string{"alpha", "beta"} {
		if _, err := backend.StartRun(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	if err := backend.AppendNotice(ctx, notice.ConfigSaved); err != nil {
		t.Fatal(err)
	}
	beta, err := backend.Notices(ctx, 0, notice.Filter{Project: "beta"}, 0)
	if err != nil || len(beta) != 1 || beta[0].Project != "beta" {
		t.Fatalf("beta's notices = %+v %v", beta, err)
	}
	saved, err := backend.Notices(ctx, 0, notice.Filter{Kinds: []notice.Kind{notice.ConfigSaved}}, 0)
	if err != nil || len(saved) != 1 || saved[0].Kind != notice.ConfigSaved {
		t.Fatalf("config notices = %+v %v", saved, err)
	}
	if none, err := backend.Notices(ctx, 0, notice.Filter{Kinds: []notice.Kind{"a.kind.never.written"}}, 0); err != nil || len(none) != 0 {
		t.Fatalf("a kind never written = %+v %v, want none", none, err)
	}
}

func appendsOwn(t *testing.T, backend Backend) {
	ctx := context.Background()
	if err := backend.AppendNotice(ctx, notice.ConfigSaved); err != nil {
		t.Fatal(err)
	}
	notices, err := backend.Notices(ctx, 0, notice.Filter{}, 0)
	if err != nil || len(notices) != 1 || notices[0].Kind != notice.ConfigSaved || notices[0].Project != "" || notices[0].Run != "" {
		t.Fatalf("notices = %+v %v, want the one config.saved", notices, err)
	}
}

func expires(t *testing.T, backend Backend) {
	ctx := context.Background()
	if _, err := backend.StartRun(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	backend.Advance(notice.Retention + time.Hour)
	recent, err := backend.StartRun(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.PruneNotices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Notices(ctx, 0, notice.Filter{}, 0); !errors.Is(err, notice.ErrExpired) {
		t.Fatalf("from before the pruned notice = %v, want ErrExpired", err)
	}
	last, err := backend.LastNotice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := backend.Notices(ctx, last-1, notice.Filter{}, 0)
	if err != nil || len(kept) != 1 || kept[0].Run != recent {
		t.Fatalf("from the oldest kept = %+v %v, want the recent run's", kept, err)
	}
	if err := backend.PruneNotices(ctx); err != nil {
		t.Fatalf("pruning again = %v", err)
	}
}

func keepsItsPlace(t *testing.T, backend Backend) {
	ctx := context.Background()
	if _, err := backend.StartRun(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	backend.Advance(notice.Retention + time.Hour)
	if err := backend.PruneNotices(ctx); err != nil {
		t.Fatal(err)
	}
	// Every notice is gone, and now is still after the last one pruned.
	last, err := backend.LastNotice(ctx)
	if err != nil || last == 0 {
		t.Fatalf("the last notice once all were pruned = %d %v, want the last one pruned", last, err)
	}
	if none, err := backend.Notices(ctx, last, notice.Filter{}, 0); err != nil || len(none) != 0 {
		t.Fatalf("from now = %+v %v, want nothing yet, not expired", none, err)
	}
	run, err := backend.StartRun(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if next, err := backend.Notices(ctx, last, notice.Filter{}, 0); err != nil || len(next) != 1 || next[0].Run != run || next[0].Sequence <= last {
		t.Fatalf("the next notice = %+v %v, want the new run's, numbered after %d", next, err, last)
	}
}
