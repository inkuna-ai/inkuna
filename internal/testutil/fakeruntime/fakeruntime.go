// Package fakeruntime is an agent runtime that runs in the test's process
// and answers as it is scripted, so a whole workflow runs with no provider,
// no CLI, and no network, the same way every time. A step's reply is
// scripted by its ID (On); Handle scripts a call by anything in its request.
// A delay is measured on the fixture's fake clock rather than waited out, so
// a stage that takes an hour takes an hour in the run's records and no time
// in the test.
package fakeruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
)

// Runtime is a fake agent runtime. The zero value completes every call: a
// read-only call with a handoff that says it looked and changed nothing, a
// writable one with no output. Set its fields before the first call.
type Runtime struct {
	// Handle, when set, answers every call, before anything On scripted. A
	// failed call keeps the Usage and Acted Handle returned, as a real
	// runtime's does.
	Handle func(ctx context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error)
	// Wait makes a call that nothing scripted block until it is cancelled.
	Wait bool
	// Resume reports that the runtime can continue a session.
	Resume bool
	// Kind is the runtime the capabilities name; empty is Codex.
	Kind domain.Runtime
	// Version is what Probe answers.
	Version string
	// Clock is what a Reply's Delay advances and its CacheFor counts from.
	// Without one a delay takes no time at all.
	Clock *fakeclock.Clock

	mu      sync.Mutex
	started []agentruntime.RunRequest
	steps   map[string][]Reply
	calls   map[string]int
}

// Reply is what one call for a step returns.
type Reply struct {
	// Handoff is the step's structured output, with the contract version
	// filled in. Output, when set, is sent as it is instead.
	Handoff *domain.HandoffResult
	Output  json.RawMessage
	// Usage, Model, and Acted are reported whether the call fails or not.
	Usage domain.Usage
	Model string
	Acted bool
	// Confidence is how the call says its usage was obtained. UsageEvent
	// sends the usage as an event the call's figures name as their source,
	// as a real runtime's totals event is.
	Confidence string
	UsageEvent bool
	// Stream are events the call streams before it answers or blocks, each
	// a runtime's JSON event, sent with it as its payload, the way a real
	// runtime stores what its CLI wrote.
	Stream []string
	// Err fails the call.
	Err error
	// Delay is how long the call takes on Clock.
	Delay time.Duration
	// Files are written into the call's working directory, path to content,
	// before it returns, so a writable step leaves a change to commit.
	Files map[string]string
	// Block makes the call wait until it is cancelled, as a step still
	// running when a person stops the run or Inkuna crashes.
	Block bool
	// Session names the session the call ran in; CacheFor is how long the
	// provider keeps it cached from when the call ends on Clock.
	Session  string
	CacheFor time.Duration
	// Denials are tool calls the runtime refused the step.
	Denials []domain.PermissionDenial
}

// New is a runtime on clock, which may be nil.
func New(clock *fakeclock.Clock) *Runtime { return &Runtime{Clock: clock} }

// PlanningCalls are the names On scripts planning's calls by: staffing a
// plan's stages, titling its task, and proposing a branching configuration.
var PlanningCalls = []string{"orchestrator", "title", "branching"}

// On scripts the calls for the step with this ID: the first call gets the
// first reply, the next the next, and the last reply answers every call
// after it. No reply is one empty reply. A call is the step's when its run
// ID is the step's ID or ends with it after "-" (round 1) or "." (a later
// round); the longest such ID wins. A planning call, whose run ID starts
// with its name instead ("orchestrator-<task>"), is scripted by that name
// (PlanningCalls). On returns the runtime, so a script reads as a list.
func (runtime *Runtime) On(stepID string, replies ...Reply) *Runtime {
	if len(replies) == 0 {
		replies = []Reply{{}}
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if runtime.steps == nil {
		runtime.steps = make(map[string][]Reply)
	}
	runtime.steps[stepID] = append([]Reply(nil), replies...)
	return runtime
}

// matches reports whether the call with runID is the step's or, for a
// planning call, the planning call's.
func matches(runID, id string) bool {
	if runID == id || strings.HasSuffix(runID, "-"+id) || strings.HasSuffix(runID, "."+id) {
		return true
	}
	return slices.Contains(PlanningCalls, id) && strings.HasPrefix(runID, id+"-")
}

// Started is every request the runtime was given, in the order the calls
// started.
func (runtime *Runtime) Started() []agentruntime.RunRequest {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	return append([]agentruntime.RunRequest(nil), runtime.started...)
}

// Calls is how many calls the step with this ID was given.
func (runtime *Runtime) Calls(stepID string) int {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	return runtime.calls[stepID]
}

// Probe reports the runtime's capabilities.
func (runtime *Runtime) Probe(context.Context) (agentruntime.Capabilities, error) {
	capabilities := runtime.Capabilities()
	capabilities.Version = runtime.Version
	return capabilities, nil
}

// Start answers a call. It sends a lifecycle event when the call starts and
// a completion event when it succeeds, unstamped, so Inkuna stamps them with
// its own clock.
func (runtime *Runtime) Start(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	reply, scripted := runtime.record(request)
	if err := sink(event(request.RunID, 0, domain.EventLifecycle, "worker started")); err != nil {
		return agentruntime.RunResult{}, err
	}
	var result agentruntime.RunResult
	switch {
	case runtime.Handle != nil:
		var err error
		if result, err = runtime.Handle(ctx, request); err != nil {
			return agentruntime.RunResult{Usage: result.Usage, Acted: result.Acted}, err
		}
	case scripted:
		for _, line := range reply.Stream {
			streamed := event(request.RunID, 0, domain.EventMessage, "fake stream")
			if err := json.Unmarshal([]byte(line), &streamed.Payload); err != nil {
				return agentruntime.RunResult{}, fmt.Errorf("fake runtime: stream %s: %w", line, err)
			}
			if err := sink(streamed); err != nil {
				return agentruntime.RunResult{}, err
			}
		}
		if reply.UsageEvent {
			usage := event(request.RunID, 0, domain.EventUsage, "fake usage")
			usage.Payload, usage.UsageSource = map[string]any{"type": "usage", "outputTokens": reply.Usage.OutputTokens}, 1
			if err := sink(usage); err != nil {
				return agentruntime.RunResult{}, err
			}
		}
		var err error
		if result, err = runtime.answer(ctx, request, reply); err != nil {
			return result, err
		}
	case runtime.Wait:
		<-ctx.Done()
		return agentruntime.RunResult{}, ctx.Err()
	}
	return withReadOnlyHandoff(request, result), sink(event(request.RunID, 1, domain.EventComplete, "worker completed"))
}

// record keeps the request and finds the reply scripted for its step.
func (runtime *Runtime) record(request agentruntime.RunRequest) (Reply, bool) {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.started = append(runtime.started, request)
	step := ""
	for id := range runtime.steps {
		if matches(request.RunID, id) && len(id) > len(step) {
			step = id
		}
	}
	if step == "" {
		return Reply{}, false
	}
	if runtime.calls == nil {
		runtime.calls = make(map[string]int)
	}
	replies, call := runtime.steps[step], runtime.calls[step]
	runtime.calls[step]++
	return replies[min(call, len(replies)-1)], true
}

// answer carries out a scripted reply.
func (runtime *Runtime) answer(ctx context.Context, request agentruntime.RunRequest, reply Reply) (agentruntime.RunResult, error) {
	result := agentruntime.RunResult{Usage: reply.Usage, Confidence: reply.Confidence, Model: reply.Model, Acted: reply.Acted, Session: reply.Session, Denials: reply.Denials}
	if reply.UsageEvent {
		result.UsageSources = []int{1}
	}
	if reply.Block {
		<-ctx.Done()
		return result, ctx.Err()
	}
	if runtime.Clock != nil {
		runtime.Clock.Advance(reply.Delay)
		if reply.CacheFor > 0 {
			result.CacheUntil = runtime.Clock.Peek().Add(reply.CacheFor)
		}
	}
	for name, content := range reply.Files {
		path := filepath.Join(request.WorkingDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return result, fmt.Errorf("fake runtime: write %s: %w", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return result, fmt.Errorf("fake runtime: write %s: %w", name, err)
		}
	}
	if reply.Err != nil {
		return result, reply.Err
	}
	result.Output = reply.Output
	if result.Output == nil && reply.Handoff != nil {
		handoff := *reply.Handoff
		handoff.Version = domain.ContractVersion
		encoded, err := json.Marshal(handoff)
		if err != nil {
			return result, fmt.Errorf("fake runtime: encode the handoff: %w", err)
		}
		result.Output = encoded
	}
	return result, nil
}

// withReadOnlyHandoff gives a read-only call that returned nothing the
// handoff a real worker's structured output would hold, since such a step
// fails without one.
func withReadOnlyHandoff(request agentruntime.RunRequest, result agentruntime.RunResult) agentruntime.RunResult {
	if request.Permission == domain.PermissionReadOnly && len(result.Output) == 0 {
		result.Output = json.RawMessage(`{"status":"completed","summary":"Looked; nothing to change"}`)
	}
	return result
}

func event(runID string, sequence int64, kind domain.EventKind, summary string) domain.RunEvent {
	return domain.RunEvent{Version: domain.ContractVersion, RunID: runID, Sequence: sequence, Kind: kind, Summary: summary}
}

// Cancel does nothing: a call ends when its context is cancelled.
func (*Runtime) Cancel(string) error { return nil }

// Capabilities are a runtime that can do everything a step asks of it.
func (runtime *Runtime) Capabilities() agentruntime.Capabilities {
	kind := runtime.Kind
	if kind == "" {
		kind = domain.RuntimeCodex
	}
	return agentruntime.Capabilities{Runtime: kind, Available: true, ReadOnly: true, WorktreeWrite: true, StructuredOutput: true, MCPDisabled: true, Resume: runtime.Resume, MCPServers: true}
}
