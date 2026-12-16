// Package operationtest is the contract every backend of the operation-ID
// store passes (docs/adr/012-engine-on-local.md). A backend's test calls
// Run with a constructor.
package operationtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/storage/operation"
)

// Backend is an operation store, with what the suite needs to drive one.
type Backend interface {
	operation.Store
	// Plan makes a plan of a new task, as planning does, under the
	// operation ctx carries, and returns the plan's ID and its task.
	// Failing, it makes nothing.
	Plan(ctx context.Context, fail bool) (plan, task string, err error)
	// DeleteTask deletes a task's history.
	DeleteTask(ctx context.Context, task string) error
	// Advance moves the backend's clock on.
	Advance(by time.Duration)
}

// Run runs the contract against a fresh backend from open for each case.
func Run(t *testing.T, open func(t *testing.T) Backend) {
	t.Helper()
	for name, test := range map[string]func(*testing.T, Backend){
		"WritesAnOperationWithTheChangeItMade":  writesWithTheChange,
		"WritesNothingWhenTheChangeFails":       writesNothingOnFailure,
		"RefusesASecondChangeUnderOneID":        refusesASecondChange,
		"KeepsARefusalSevenDays":                keepsARefusalSevenDays,
		"KeepsAnOperationAsLongAsItsTask":       keepsAsLongAsItsTask,
		"WritesOnlyTheKindItCarries":            writesOnlyItsKind,
		"DoesNotFindAnOperationItWasNeverGiven": findsNothingUnknown,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, open(t))
		})
	}
}

func pending(id string, kind operation.Kind) *operation.Pending {
	return &operation.Pending{ID: id, Kind: kind, Hash: "hash-of-" + id}
}

func writesWithTheChange(t *testing.T, backend Backend) {
	ctx := context.Background()
	op := pending("cli:1", operation.KindPlan)
	plan, task, err := backend.Plan(operation.With(ctx, op), false)
	if err != nil {
		t.Fatal(err)
	}
	if !op.Written() {
		t.Fatal("the change did not mark its operation written")
	}
	got, err := backend.Operation(ctx, "cli:1")
	if err != nil || got.Kind != operation.KindPlan || got.Hash != "hash-of-cli:1" || got.Object != plan || got.Task != task || len(got.Refusal) != 0 || got.CreatedAt.IsZero() {
		t.Fatalf("operation = %+v %v, want it naming plan %s of task %s", got, err, plan, task)
	}
}

func writesNothingOnFailure(t *testing.T, backend Backend) {
	ctx := context.Background()
	op := pending("cli:2", operation.KindPlan)
	if _, _, err := backend.Plan(operation.With(ctx, op), true); err == nil {
		t.Fatal("the failing change succeeded")
	}
	if op.Written() {
		t.Fatal("a failed change marked its operation written")
	}
	if _, err := backend.Operation(ctx, "cli:2"); !errors.Is(err, operation.ErrNotFound) {
		t.Fatalf("after a failed change the operation is %v, want none", err)
	}
}

func refusesASecondChange(t *testing.T, backend Backend) {
	ctx := context.Background()
	if _, _, err := backend.Plan(operation.With(ctx, pending("cli:3", operation.KindPlan)), false); err != nil {
		t.Fatal(err)
	}
	again := pending("cli:3", operation.KindPlan)
	if _, _, err := backend.Plan(operation.With(ctx, again), false); !errors.Is(err, operation.ErrTaken) {
		t.Fatalf("a second change under one ID = %v, want ErrTaken", err)
	}
	if again.Written() {
		t.Fatal("the refused second change marked its operation written")
	}
	if err := backend.SaveRefusal(ctx, operation.Record{ID: "cli:3", Kind: operation.KindPlan, Hash: "h", Refusal: []byte(`{}`)}); !errors.Is(err, operation.ErrTaken) {
		t.Fatalf("a refusal under a taken ID = %v, want ErrTaken", err)
	}
}

func keepsARefusalSevenDays(t *testing.T, backend Backend) {
	ctx := context.Background()
	refusal := operation.Record{ID: "cli:4", Kind: operation.KindApprove, Hash: "h", Refusal: []byte(`{"code":"state","reason":"not now"}`)}
	if err := backend.SaveRefusal(ctx, refusal); err != nil {
		t.Fatal(err)
	}
	got, err := backend.Operation(ctx, "cli:4")
	if err != nil || string(got.Refusal) != string(refusal.Refusal) || got.Object != "" {
		t.Fatalf("refusal = %+v %v", got, err)
	}
	backend.Advance(operation.RefusalRetention - time.Minute)
	if _, err := backend.Operation(ctx, "cli:4"); err != nil {
		t.Fatalf("a refusal within its retention = %v, want it kept", err)
	}
	backend.Advance(2 * time.Minute)
	if _, err := backend.Operation(ctx, "cli:4"); !errors.Is(err, operation.ErrNotFound) {
		t.Fatalf("a refusal past its retention = %v, want it gone", err)
	}
	// The ID is free again, and its new refusal is kept for its own
	// retention.
	if err := backend.SaveRefusal(ctx, refusal); err != nil {
		t.Fatalf("the ID of an expired refusal = %v, want it free", err)
	}
	if _, err := backend.Operation(ctx, "cli:4"); err != nil {
		t.Fatalf("the new refusal = %v, want it kept", err)
	}
}

func keepsAsLongAsItsTask(t *testing.T, backend Backend) {
	ctx := context.Background()
	_, task, err := backend.Plan(operation.With(ctx, pending("cli:5", operation.KindPlan)), false)
	if err != nil {
		t.Fatal(err)
	}
	backend.Advance(30 * 24 * time.Hour)
	if _, err := backend.Operation(ctx, "cli:5"); err != nil {
		t.Fatalf("an operation that made an object, a month on = %v, want it kept", err)
	}
	if err := backend.DeleteTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Operation(ctx, "cli:5"); !errors.Is(err, operation.ErrNotFound) {
		t.Fatalf("once its task's history is deleted the operation is %v, want it gone", err)
	}
}

func writesOnlyItsKind(t *testing.T, backend Backend) {
	ctx := context.Background()
	op := pending("cli:6", operation.KindStart)
	if _, _, err := backend.Plan(operation.With(ctx, op), false); err != nil {
		t.Fatal(err)
	}
	if op.Written() {
		t.Fatal("a plan's change wrote a start's operation")
	}
	if _, err := backend.Operation(ctx, "cli:6"); !errors.Is(err, operation.ErrNotFound) {
		t.Fatalf("operation = %v, want none", err)
	}
}

func findsNothingUnknown(t *testing.T, backend Backend) {
	if _, err := backend.Operation(context.Background(), "cli:never"); !errors.Is(err, operation.ErrNotFound) {
		t.Fatalf("an unknown ID = %v, want ErrNotFound", err)
	}
}
