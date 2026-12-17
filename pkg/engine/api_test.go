package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
)

func allow(value bool) *bool { return &value }

func micros(value int64) *int64 { return &value }

// samples are one filled-in value of every request and result Engine takes
// or returns. A type added to the API without one fails
// TestEveryRequestAndResultHasASample.
func samples() []any {
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	usage := event.Usage{InputTokens: 100, CacheWriteTokens: 10, CacheReadTokens: 50, OutputTokens: 20, Turns: 2, CostMicros: micros(12_500), CostSource: event.CostReported}
	run := Run{
		SchemaVersion: SchemaVersion, ID: "run-1", Plan: "plan-1", Digest: "ab12", Project: "project", Task: "task-1", Title: "Fix cancellation",
		State: RunWaiting, Round: 2, Waiting: []DecisionID{"decision-1"}, Branch: "feature/64-cancel", StartedAt: at, FinishedAt: at.Add(time.Minute),
		Cost: usage, LastEvent: "41",
	}
	return []any{
		PlanRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:1", Project: "project", Rule: "default", Restaff: true,
			Task: &TaskRequest{Title: "Fix cancellation", Objective: "Cancel stops the worker", AcceptanceCriteria: []string{"no orphan"}, Constraints: []string{"no new deps"},
				Labels: []string{"bug"}, Kind: "implementation", Source: &Source{Kind: "github", Reference: "#64"}}},
		PlanRequest{OperationID: "cli:host:2", Project: "project", From: "run-0"},
		Plan{SchemaVersion: SchemaVersion, ID: "plan-1", Digest: "ab12", Project: "project", Task: "task-1", Title: "Fix cancellation", From: "run-0", Rule: "default",
			Stages: []Stage{{ID: "implement", Title: "Implement", Kind: "agent", Agent: "implementer", Runtime: "claude", Model: "sonnet", Permission: "worktree", DependsOn: []string{"plan"}}},
			Notes:  []string{"Staffed by the orchestrator."}, Cost: usage, Document: json.RawMessage(`{"documentVersion":1,"task":{},"workflow":{}}`)},
		ReviseRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:3", Plan: "plan-1", Digest: "ab12", Document: json.RawMessage(`{"documentVersion":1}`)},
		ApproveRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:9", Plan: "plan-1", Digest: "cd34"},
		Approval{SchemaVersion: SchemaVersion, ID: "approval-1", Plan: "plan-1", Digest: "cd34", PolicyDigest: "ef56", Approver: "ada", ApprovedAt: at, State: ApprovalUsed, Run: "run-1"},
		StartRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:4", Approval: "approval-1",
			Resume: &ResumeFrom{Round: 2, StartOver: true, Discard: true, Changes: []string{"internal/app.go"}}},
		run,
		RunQuery{Project: "project", Task: "task-1", States: []RunState{RunRunning, RunWaiting}, Limit: 20, After: "page-2"},
		RunPage{SchemaVersion: SchemaVersion, Runs: []Run{run}, Next: "page-3"},
		ChangeQuery{Kinds: []ChangeKind{ChangeRunChanged}, Project: "project"},
		Change{SchemaVersion: SchemaVersion, Cursor: "9", Kind: ChangeDecisionWaiting, Project: "project", Run: "run-1", Decision: "decision-1", Time: at},
		DecisionQuery{Run: "run-1", Project: "project", States: []DecisionState{DecisionPending}},
		Decision{SchemaVersion: SchemaVersion, ID: "decision-1", Run: "run-1", Stage: "implement", Round: 2, Kind: event.GatePermission, State: DecisionAnswered,
			AskedBy: "implementer", Question: "Allow go test?", Options: []string{"Allow for this run", "Deny"}, Asks: []string{"go test ./..."}, Verdict: event.VerdictGranted, AnsweredBy: "ada"},
		DecideRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:5", Decision: "decision-1", Run: "run-1", Stage: "implement", Round: 2, Allow: allow(true)},
		Decision{SchemaVersion: SchemaVersion, ID: "decision-2", Run: "run-1", Stage: "approval", Round: 2, Kind: event.GateReview, State: DecisionPending,
			AskedBy: "rule", Question: "Approve the run?", Target: "implement"},
		DecideRequest{OperationID: "cli:host:6", Decision: "decision-2", Run: "run-1", Stage: "approval", Round: 2, Review: &Review{Changes: []ReviewChange{{Stage: "implement", Text: "Handle an empty name."}}}},
		CancelRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:7", Run: "run-1"},
		SendBackRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:10", Run: "run-1", Round: 2, Changes: []ReviewChange{{Stage: "implement", Text: "Handle an empty name."}}},
		ResumeRequest{SchemaVersion: SchemaVersion, OperationID: "cli:host:8", Run: "run-1", Round: 2, Discard: true, Changes: []string{"internal/app.go"}},
		Refusal{Code: RefusalPolicy, Reason: "Pushing to main is not allowed.", Policy: "acme/push"},
	}
}

func TestEveryRequestAndResultRoundTripsThroughJSON(t *testing.T) {
	t.Parallel()
	for _, sample := range samples() {
		data, err := json.Marshal(sample)
		if err != nil {
			t.Fatalf("%T: %v", sample, err)
		}
		back := reflect.New(reflect.TypeOf(sample))
		if err := json.Unmarshal(data, back.Interface()); err != nil {
			t.Fatalf("%T: %v", sample, err)
		}
		if got := back.Elem().Interface(); !reflect.DeepEqual(got, sample) {
			t.Errorf("%T reads back as\n%+v\nwant\n%+v\nfrom %s", sample, got, sample, data)
		}
	}
}

// engineTypes are the request and result types Engine's methods take and
// return, found by reading the interface, so a new method's types are
// checked too.
func engineTypes() []reflect.Type {
	seen := map[reflect.Type]bool{}
	var types []reflect.Type
	add := func(typ reflect.Type) {
		if typ.Kind() == reflect.Struct && typ.PkgPath() == reflect.TypeFor[Plan]().PkgPath() && !seen[typ] {
			seen[typ] = true
			types = append(types, typ)
		}
	}
	engine := reflect.TypeFor[Engine]()
	for method := range engine.Methods() {
		for in := range method.Type.Ins() {
			add(in)
		}
		for out := range method.Type.Outs() {
			add(out)
		}
	}
	return types
}

func TestEveryRequestAndResultHasASample(t *testing.T) {
	t.Parallel()
	sampled := map[reflect.Type]bool{}
	for _, sample := range samples() {
		sampled[reflect.TypeOf(sample)] = true
	}
	for _, typ := range engineTypes() {
		if !sampled[typ] {
			t.Errorf("%s has no sample in samples(), so its JSON is not checked", typ.Name())
		}
	}
}

// A result says which version it is; a request may leave its version out,
// which means the engine's current one.
func TestEveryRequestAndResultCarriesItsSchemaVersion(t *testing.T) {
	t.Parallel()
	for _, typ := range engineTypes() {
		if strings.HasSuffix(typ.Name(), "Query") {
			continue
		}
		field, ok := typ.FieldByName("SchemaVersion")
		if !ok {
			t.Errorf("%s has no SchemaVersion", typ.Name())
			continue
		}
		tag := field.Tag.Get("json")
		isRequest := strings.HasSuffix(typ.Name(), "Request")
		if isRequest != strings.Contains(tag, "omitempty") {
			t.Errorf("%s's SchemaVersion is tagged %q: a request's may be left out, a result's is always sent", typ.Name(), tag)
		}
	}
	for _, sample := range samples() {
		data, _ := json.Marshal(sample)
		name := reflect.TypeOf(sample).Name()
		if !strings.HasSuffix(name, "Request") && !strings.HasSuffix(name, "Query") && name != "Refusal" && !strings.Contains(string(data), `"schemaVersion":1`) {
			t.Errorf("%s does not say it is version 1: %s", name, data)
		}
	}
}

// ADR-010 and ADR-011 fix the method list. Adding one to Engine breaks
// every implementation outside this module, so it is a decision, not an
// edit.
func TestTheEngineHasTheMethodsTheRecordsDecide(t *testing.T) {
	t.Parallel()
	var got []string
	for method := range reflect.TypeFor[Engine]().Methods() {
		got = append(got, method.Name)
	}
	want := []string{"Approve", "Cancel", "Changes", "Decide", "Decisions", "Plan", "Resume", "Revise", "Run", "RunEvents", "Runs", "Start"}
	if !slices.Equal(got, want) {
		t.Fatalf("Engine has %v, want %v", got, want)
	}
}

func TestAnOperationIDHasTheFormAnEngineAccepts(t *testing.T) {
	t.Parallel()
	for _, id := range []OperationID{"a", "cli:host-1:42", "3f2a9c1e-7b4d-4c1a-9e2f-0a1b2c3d4e5f", "run_1.start", OperationID(strings.Repeat("x", 128))} {
		if err := id.Validate(); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
	for _, id := range []OperationID{"", OperationID(strings.Repeat("x", 129)), "has space", "slash/here", "é", "new\nline"} {
		err := id.Validate()
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != RefusalInvalid {
			t.Errorf("%q: %v, want a refusal of the request", id, err)
		}
	}
}

func TestErrorsMatchThroughWrapping(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{ErrNotFound, ErrClosed, ErrDataDirInUse, ErrOperationConflict, ErrSubscriberBehind, ErrCursorExpired, ErrPlanChanged} {
		if wrapped := fmt.Errorf("start run-1: %w", sentinel); !errors.Is(wrapped, sentinel) {
			t.Errorf("%v does not match through wrapping", sentinel)
		}
	}
	err := fmt.Errorf("decide decision-1: %w", &Refusal{Code: RefusalPolicy, Reason: "Pushing to main is not allowed.", Policy: "acme/push"})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != RefusalPolicy || refusal.Policy != "acme/push" {
		t.Fatalf("a refusal is found through wrapping: %v", err)
	}
	if !strings.Contains(err.Error(), "Pushing to main is not allowed.") || !strings.Contains(err.Error(), "acme/push") {
		t.Errorf("a refusal says its reason and policy: %v", err)
	}
}
