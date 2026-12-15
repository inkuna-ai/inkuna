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
		facts := Facts(domain.RunEvent{Kind: kind, Timestamp: time.Now()}, Attempt{Run: "run"}, Prior{}, false)
		if facts.Kind == event.KindStageOther || facts.Kind == "" {
			t.Errorf("stored kind %q has no envelope kind", kind)
		}
	}
}

func TestAnErrorEndsTheAttemptOnlyWhenItsCodeDoes(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	prior := Prior{Started: 1, StartedAt: started}
	cases := []struct {
		name    string
		code    string
		state   string
		last    bool
		kind    event.Kind
		outcome event.Outcome
	}{
		{"cancelled", string(event.CodeCancelled), "", false, event.KindStageFinished, event.OutcomeCancelled},
		{"exited", string(event.CodeWorkerExited), "", false, event.KindStageFinished, event.OutcomeFailed},
		{"reported failure", string(event.CodeWorkerFailed), "", false, event.KindStageFinished, event.OutcomeFailed},
		{"from the provider's stream", string(event.CodeRuntimeError), "", false, event.KindStageError, ""},
		{"stored before codes, last of a failed attempt", "", "failed", true, event.KindStageFinished, event.OutcomeFailed},
		{"stored before codes, last of an interrupted attempt", "", "interrupted", true, event.KindStageFinished, event.OutcomeInterrupted},
		{"stored before codes, not the last", "", "failed", false, event.KindStageError, ""},
		{"stored before codes, last of a completed attempt", "", "completed", true, event.KindStageError, ""},
	}
	for _, tc := range cases {
		facts := Facts(domain.RunEvent{Kind: domain.EventError, Code: tc.code, Timestamp: started.Add(time.Second)}, Attempt{Run: "run", State: tc.state}, prior, tc.last)
		if facts.Kind != tc.kind || facts.Outcome != tc.outcome || facts.Error == nil {
			t.Errorf("%s: %s %s %+v, want %s %s with a code", tc.name, facts.Kind, facts.Outcome, facts.Error, tc.kind, tc.outcome)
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
	facts := Facts(domain.RunEvent{Kind: domain.EventLifecycle}, Attempt{Run: "run"}, Prior{Started: 3}, false)
	if facts.Kind != event.KindStageOther || facts.Parent != 3 {
		t.Fatalf("a lifecycle event after the attempt started: %+v", facts)
	}
}
