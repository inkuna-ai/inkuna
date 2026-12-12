package fakeruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

var _ agentruntime.AgentRuntime = (*Runtime)(nil)

func start(t *testing.T, runtime *Runtime, request agentruntime.RunRequest) (agentruntime.RunResult, []domain.RunEvent, error) {
	t.Helper()
	var events []domain.RunEvent
	result, err := runtime.Start(context.Background(), request, func(event domain.RunEvent) error {
		events = append(events, event)
		return nil
	})
	return result, events, err
}

func TestAnUnscriptedCallCompletes(t *testing.T) {
	runtime := &Runtime{}
	result, events, err := start(t, runtime, agentruntime.RunRequest{RunID: "run-1-review", Permission: domain.PermissionReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	var handoff domain.HandoffResult
	if err := json.Unmarshal(result.Output, &handoff); err != nil || handoff.Status != "completed" {
		t.Fatalf("a read-only call returned %s (%v), want a completed handoff", result.Output, err)
	}
	if len(events) != 2 || events[0].Kind != domain.EventLifecycle || events[1].Kind != domain.EventComplete || !events[0].Timestamp.IsZero() {
		t.Fatalf("events = %+v, want an unstamped start and completion", events)
	}
	if got := runtime.Started(); len(got) != 1 || got[0].RunID != "run-1-review" {
		t.Fatalf("Started = %+v", got)
	}
}

func TestRepliesAreGivenToTheirStepInOrderAndTheLastRepeats(t *testing.T) {
	clock := fakeclock.New()
	broken := errors.New("tests failed")
	runtime := New(clock).
		On("implement",
			Reply{Err: broken, Usage: domain.Usage{InputTokens: 10}, Delay: time.Hour},
			Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "Fixed it"}, Files: map[string]string{"src/fix.go": "package src\n"}, Usage: domain.Usage{InputTokens: 20, OutputTokens: 5}, Session: "session-1", CacheFor: 5 * time.Minute}).
		On("review", Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "Looks right"}})
	worktree := t.TempDir()

	before := clock.Peek()
	failed, _, err := start(t, runtime, agentruntime.RunRequest{RunID: "run-1-implement", WorkingDir: worktree, Permission: domain.PermissionWorktree})
	if !errors.Is(err, broken) || failed.Usage.InputTokens != 10 {
		t.Fatalf("first call = %+v, %v; want the scripted failure with its usage", failed, err)
	}
	if got := clock.Peek().Sub(before); got != time.Hour {
		t.Fatalf("the call took %v on the clock, want an hour", got)
	}
	for _, runID := range []string{"run-1.r2.implement", "run-1.r3.implement"} {
		result, _, err := start(t, runtime, agentruntime.RunRequest{RunID: runID, WorkingDir: worktree, Permission: domain.PermissionWorktree})
		if err != nil {
			t.Fatal(err)
		}
		var handoff domain.HandoffResult
		if err := json.Unmarshal(result.Output, &handoff); err != nil || handoff.Summary != "Fixed it" || handoff.Version != domain.ContractVersion {
			t.Fatalf("%s returned %s (%v)", runID, result.Output, err)
		}
		if result.Session != "session-1" || !result.CacheUntil.Equal(clock.Peek().Add(5*time.Minute)) {
			t.Fatalf("%s: session %q cached until %v", runID, result.Session, result.CacheUntil)
		}
	}
	if data, err := os.ReadFile(filepath.Join(worktree, "src", "fix.go")); err != nil || string(data) != "package src\n" {
		t.Fatalf("the scripted file was not written: %q %v", data, err)
	}
	if runtime.Calls("implement") != 3 || runtime.Calls("review") != 0 {
		t.Fatalf("calls: implement %d, review %d", runtime.Calls("implement"), runtime.Calls("review"))
	}
}

func TestTheLongestMatchingStepIDWins(t *testing.T) {
	runtime := (&Runtime{}).
		On("review", Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "review"}}).
		On("security-review", Reply{Handoff: &domain.HandoffResult{Status: "completed", Summary: "security"}})
	result, _, err := start(t, runtime, agentruntime.RunRequest{RunID: "run-1-security-review"})
	if err != nil {
		t.Fatal(err)
	}
	var handoff domain.HandoffResult
	if err := json.Unmarshal(result.Output, &handoff); err != nil || handoff.Summary != "security" {
		t.Fatalf("got %s (%v), want the security review's reply", result.Output, err)
	}
}

func TestABlockedCallEndsWhenCancelled(t *testing.T) {
	runtime := (&Runtime{}).On("implement", Reply{Block: true})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := runtime.Start(ctx, agentruntime.RunRequest{RunID: "run-1-implement"}, func(domain.RunEvent) error { return nil })
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a blocked call returned before it was cancelled: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled call returned %v", err)
	}
}

func TestHandleAnswersBeforeTheScript(t *testing.T) {
	runtime := &Runtime{Handle: func(context.Context, agentruntime.RunRequest) (agentruntime.RunResult, error) {
		return agentruntime.RunResult{Usage: domain.Usage{InputTokens: 3}, Acted: true, Model: "dropped"}, errors.New("handled")
	}}
	runtime.On("implement", Reply{Handoff: &domain.HandoffResult{Status: "completed"}})
	result, _, err := start(t, runtime, agentruntime.RunRequest{RunID: "run-1-implement"})
	if err == nil || err.Error() != "handled" || result.Usage.InputTokens != 3 || !result.Acted || result.Model != "" {
		t.Fatalf("got %+v, %v; want Handle's failure with only its usage and Acted", result, err)
	}
}

func TestCapabilitiesNameTheKind(t *testing.T) {
	if got := (&Runtime{}).Capabilities(); got.Runtime != domain.RuntimeCodex || got.Resume {
		t.Fatalf("zero value capabilities = %+v", got)
	}
	if got := (&Runtime{Kind: domain.RuntimeClaude, Resume: true}).Capabilities(); got.Runtime != domain.RuntimeClaude || !got.Resume {
		t.Fatalf("capabilities = %+v", got)
	}
}

func TestPlanningCallsAreScriptedByTheirName(t *testing.T) {
	runtime := (&Runtime{}).
		On("orchestrator", Reply{Output: json.RawMessage(`{"stages":[]}`)}).
		On("title", Reply{Output: json.RawMessage(`{"title":"A title"}`)})
	for runID, want := range map[string]string{"orchestrator-task-1": `{"stages":[]}`, "title-task-1": `{"title":"A title"}`} {
		result, _, err := start(t, runtime, agentruntime.RunRequest{RunID: runID, Permission: domain.PermissionReadOnly})
		if err != nil || string(result.Output) != want {
			t.Fatalf("%s returned %s (%v), want %s", runID, result.Output, err, want)
		}
	}
	// Only planning's names match a run ID's start: a step named "run" is
	// not every step of every run.
	runtime.On("run", Reply{Err: errors.New("matched by prefix")})
	if _, _, err := start(t, runtime, agentruntime.RunRequest{RunID: "run-1-implement", Permission: domain.PermissionWorktree}); err != nil {
		t.Fatalf("a step named run answered another step's call: %v", err)
	}
}

func TestOnWithNoReplyCompletesTheCall(t *testing.T) {
	runtime := (&Runtime{}).On("security")
	result, _, err := start(t, runtime, agentruntime.RunRequest{RunID: "run-1-security", Permission: domain.PermissionReadOnly})
	if err != nil || len(result.Output) == 0 || runtime.Calls("security") != 1 {
		t.Fatalf("got %s, %v after %d calls; want a completed call", result.Output, err, runtime.Calls("security"))
	}
}
