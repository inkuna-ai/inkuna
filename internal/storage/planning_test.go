package storage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// What planning decided is kept with its plan and read back as it was
// written; a plan saved before it was kept reads as nothing decided.
func TestPlanningIsKeptWithItsPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backend := operationsStore(t)
	plan, _, err := backend.Plan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if planning, err := backend.Planning(ctx, plan); err != nil || !reflect.DeepEqual(planning, Planning{}) {
		t.Fatalf("a plan nothing was kept for read %+v, %v", planning, err)
	}
	kept := Planning{
		Decision:       json.RawMessage(`{"assignments":[{"stepId":"implement","agent":"implementer"}]}`),
		Events:         []domain.RunEvent{{Version: 1, Kind: domain.EventLifecycle, Summary: "Staffed 1 stage"}},
		StaffingReused: "2026-12-18T09:00:00Z",
	}
	if err := backend.SavePlanning(ctx, plan, kept); err != nil {
		t.Fatal(err)
	}
	read, err := backend.Planning(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if string(read.Decision) != string(kept.Decision) || read.StaffingReused != kept.StaffingReused || len(read.Events) != 1 || read.Events[0].Summary != "Staffed 1 stage" {
		t.Fatalf("read %+v, want %+v", read, kept)
	}
	if err := backend.SavePlanning(ctx, "plan-never-saved", kept); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("keeping planning for a plan the store does not hold returned %v", err)
	}
	if _, err := backend.Planning(ctx, "plan-never-saved"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("reading the planning of a plan the store does not hold returned %v", err)
	}
}
