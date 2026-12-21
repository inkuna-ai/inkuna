package eventlog

import (
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// A kind added to domain.RunEvent is published as stage.other until it is
// mapped here, which this test says.
func TestEveryStoredKindMapsToAnEnvelopeKind(t *testing.T) {
	t.Parallel()
	for _, kind := range domain.EventKinds() {
		facts := Facts(domain.RunEvent{Kind: kind, Timestamp: time.Now()}, Attempt{Run: "run"}, Prior{})
		if facts.Kind == event.KindStageOther || facts.Kind == "" {
			t.Errorf("stored kind %q has no envelope kind", kind)
		}
	}
}

// A runtime reports results and errors along the way, and so do a step's
// checks, so no stored event ends an attempt: one that did would let an
// attempt finish twice, or fail after it succeeded.
func TestNoStoredEventEndsAnAttempt(t *testing.T) {
	t.Parallel()
	for _, kind := range domain.EventKinds() {
		for _, code := range append([]event.ErrorCode{""}, event.ErrorCodes()...) {
			facts := Facts(domain.RunEvent{Kind: kind, Code: string(code), Timestamp: time.Now()}, Attempt{Run: "run"}, Prior{Started: 1})
			if facts.Kind == event.KindStageFinished || facts.Outcome != "" {
				t.Errorf("a stored %s event with code %q ended the attempt: %+v", kind, code, facts)
			}
		}
	}
}

// A check is reported by a result or an error, so only those carry its
// facts: any other kind keeps none, whatever the event holds.
func TestOnlyAResultOrAnErrorCarriesACheck(t *testing.T) {
	t.Parallel()
	code := 2
	for _, kind := range domain.EventKinds() {
		stored := domain.RunEvent{Kind: kind, Timestamp: time.Now(), Check: &domain.CheckFacts{Position: 1, Duration: -time.Second, ExitCode: &code}}
		facts := Facts(stored, Attempt{Run: "run"}, Prior{Started: 1})
		reports := facts.Kind == event.KindStageResult || facts.Kind == event.KindStageError
		if reports != (facts.Check != nil) {
			t.Errorf("a stored %s event (%s) has check %+v", kind, facts.Kind, facts.Check)
			continue
		}
		if reports {
			if facts.Check.Position != 1 || facts.Check.DurationMs != 0 || facts.Check.ExitCode == nil || *facts.Check.ExitCode != 2 {
				t.Errorf("a stored %s event's check is %+v: a clock that went back is 0 ms", kind, facts.Check)
			}
			code = 3
			if *facts.Check.ExitCode != 2 {
				t.Errorf("the check's exit code is shared with the stored event's")
			}
			code = 2
		}
	}
}

func TestAnAttemptFinishesWithItsStatesOutcome(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	prior := Prior{Started: 1, StartedAt: started}
	cases := []struct {
		state   string
		code    event.ErrorCode
		outcome event.Outcome
		error   event.ErrorCode
	}{
		{"completed", "", event.OutcomeSucceeded, ""},
		{"completed", event.CodeRuntimeError, event.OutcomeSucceeded, ""},
		{"failed", event.CodeWorkerExited, event.OutcomeFailed, event.CodeWorkerExited},
		// A failed check records an error without a code.
		{"failed", "", event.OutcomeFailed, event.CodeUnknown},
		{"cancelled", "", event.OutcomeCancelled, event.CodeCancelled},
		{"interrupted", "", event.OutcomeInterrupted, event.CodeUnknown},
	}
	for _, tc := range cases {
		facts, ok := Finished(Attempt{Run: "run", ID: "attempt"}, prior, tc.state, tc.code, started.Add(1500*time.Millisecond))
		var code event.ErrorCode
		if facts.Error != nil {
			code = facts.Error.Code
		}
		if !ok || facts.Kind != event.KindStageFinished || facts.Outcome != tc.outcome || code != tc.error || facts.Parent != 1 || facts.DurationMs == nil || *facts.DurationMs != 1500 {
			t.Errorf("%s after %q: %+v %v", tc.state, tc.code, facts, ok)
		}
	}
	for _, state := range []string{"running", "reviewing", ""} {
		if _, ok := Finished(Attempt{Run: "run"}, prior, state, "", started); ok {
			t.Errorf("%q is not an end", state)
		}
	}
}

func TestOnlyRelativePathsInsideTheRunAreKept(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"internal/app.go": "internal/app.go", "./docs/x.md": "docs/x.md", `internal\win.go`: "internal/win.go", "a/../b.go": "b.go",
		"/etc/passwd": "", "~/notes": "", "C:/Users/someone": "", `C:\Users\someone`: "", "../other.go": "", "..": "", ".": "", "": "",
	} {
		got, ok := RelativePath(name)
		if (want == "") == ok || got != want {
			t.Errorf("RelativePath(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
}

func TestALaterLifecycleEventIsNotASecondStart(t *testing.T) {
	t.Parallel()
	facts := Facts(domain.RunEvent{Kind: domain.EventLifecycle}, Attempt{Run: "run"}, Prior{Started: 3})
	if facts.Kind != event.KindStageOther || facts.Parent != 3 {
		t.Fatalf("a lifecycle event after the attempt started: %+v", facts)
	}
}
