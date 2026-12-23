package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// replayService is a service whose step runs on runtime kind, through its
// real adapter, with a fake CLI that prints the stream a script picks.
func replayService(t *testing.T, kind domain.Runtime, script string) (*Service, domain.WorkflowSpec) {
	t.Helper()
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), string(kind)), script)
	service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
	adapters := map[domain.Runtime]func(string) agentruntime.AgentRuntime{domain.RuntimeClaude: agentruntime.NewClaude, domain.RuntimeCodex: agentruntime.NewCodex, domain.RuntimeCopilot: agentruntime.NewCopilot, domain.RuntimeAntigravity: agentruntime.NewAntigravity}
	service.runtimes[kind] = adapters[kind](binary)
	spec := workflowTestSpec(t, service)
	for index := range spec.Steps {
		spec.Steps[index].Runtime = kind
		spec.Steps[index].Budget.MaxOutputBytes = 1 << 20
	}
	return service, savePlanned(t, service, spec)
}

func writeStream(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stream.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func recordedStream(t *testing.T, kind domain.Runtime) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "runtime", "testdata", "usage", string(kind)+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func workerCalls(t *testing.T, service *Service, runID string) []domain.UsageRecord {
	t.Helper()
	usage, err := service.RunUsage(runID)
	if err != nil {
		t.Fatal(err)
	}
	return usage.Calls
}

// Recorded streams of each built-in runtime, replayed through its adapter,
// are stored as one exact row each, traced to the events they came from,
// and add up exactly; storing a row again stores nothing.
func TestRecordedStreamsAreStoredExactlyOnce(t *testing.T) {
	t.Parallel()
	reasoning, thinking := 0, 271
	for kind, want := range map[domain.Runtime]struct {
		usage   domain.Usage
		sources int
		// micros is the call's cost, checked when it is not zero.
		micros int64
	}{
		// The result's totals replace its messages, one of them repeated as
		// Claude Code repeats a message for each of its content blocks.
		domain.RuntimeClaude: {domain.Usage{InputTokens: 8, CacheWriteTokens: 28325, LongCacheWriteTokens: 28325, CacheReadTokens: 27913, OutputTokens: 192, ReportedMicros: 6041, Turns: 3}, 1, 6041},
		domain.RuntimeCodex:  {domain.Usage{InputTokens: 315, CacheReadTokens: 24448, OutputTokens: 122, ReasoningTokens: &reasoning}, 1, 0},
		// Copilot's three messages and the premium requests of its result.
		domain.RuntimeCopilot: {domain.Usage{OutputTokens: 381, PremiumMilli: 330, Turns: 3}, 4, 0},
		// gemini-4-neon-medium, whose thinking is part of its output:
		// 15,871 x $3 + 11,238 x $0.15 + 364 x $15 per million.
		domain.RuntimeAntigravity: {domain.Usage{InputTokens: 15871, CacheReadTokens: 11238, OutputTokens: 364, ReasoningTokens: &thinking, Turns: 1}, 1, 54_759},
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			lines := recordedStream(t, kind)
			if kind == domain.RuntimeClaude {
				repeated := append([]string{}, lines[:2]...)
				lines = append(append(repeated, lines[1]), lines[2:]...)
			}
			stream := writeStream(t, lines...)
			// Copilot lists its MCP servers first, so the worker starts none.
			// Antigravity is asked whether it is signed in, and is.
			script := "#!/bin/sh\ncase \"$*\" in *'login --status') exit 0;; esac\nif [ \"$1\" = mcp ]; then echo '{\"mcpServers\":{}}'; exit 0; fi\ncat >/dev/null\ncat '" + stream + "'\n"
			service, spec := replayService(t, kind, script)
			run := startSpec(t, service, spec)
			waitForWorkflowRun(t, service, run.ID, "completed")
			calls := workerCalls(t, service, run.ID)
			if len(calls) != 1 {
				t.Fatalf("calls = %+v", calls)
			}
			call := calls[0]
			if !sameUsage(call.Usage, want.usage) || call.Confidence != domain.ConfidenceExact || len(call.Sources) != want.sources || call.CallKey == "" {
				t.Fatalf("%s call = %+v, want %+v, exact, %d sources", kind, call, want.usage, want.sources)
			}
			if want.micros != 0 && call.Cost.Micros != want.micros {
				t.Fatalf("%s cost = %+v, want %d", kind, call.Cost, want.micros)
			}
			// Stored again, as a recovery that found it stored would, it is
			// still one row, and the totals do not move.
			before, err := TaskCostOf(context.Background(), service, spec.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if id, err := service.store.RecordUsage(context.Background(), call); err != nil || id != call.ID {
				t.Fatalf("stored again = %d, %v; want %d", id, err, call.ID)
			}
			after, err := TaskCostOf(context.Background(), service, spec.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Total.Calls != 1 || after.Total.BestMicros != before.Total.BestMicros || after.Total.BestMicros != call.Cost.Micros {
				t.Fatalf("totals after storing again = %+v, before %+v", after.Total, before.Total)
			}
		})
	}
}

// sameUsage compares usages by their reasoning tokens' value.
func sameUsage(left, right domain.Usage) bool {
	if (left.ReasoningTokens == nil) != (right.ReasoningTokens == nil) || left.ReasoningTokens != nil && *left.ReasoningTokens != *right.ReasoningTokens {
		return false
	}
	left.ReasoningTokens, right.ReasoningTokens = nil, nil
	return left == right
}

// A Claude Code step that asks a peer resumes its session for its next
// turn, whose totals are the session's: the turn is stored as derived, the
// session's earlier cost taken off and its first turn named as its
// baseline, and the run's cost adds up to exactly what each call spent.
func TestAResumedSessionIsStoredDerivedAndAddsUpExactly(t *testing.T) {
	t.Parallel()
	structured := func(handoff domain.HandoffResult) string {
		var output map[string]any
		if err := json.Unmarshal(handoffJSON(t, handoff), &output); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(output)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	result := func(handoff domain.HandoffResult, cost string, output int) string {
		return `{"type":"result","subtype":"success","num_turns":1,"session_id":"session-1","total_cost_usd":` + cost +
			`,"usage":{"input_tokens":5,"cache_read_input_tokens":900,"output_tokens":` + strconv.Itoa(output) + `},"structured_output":` + structured(handoff) + `}`
	}
	init := `{"type":"system","subtype":"init","session_id":"session-1","model":"claude-haiku-5-5","apiKeySource":"none"}`
	message := `{"type":"assistant","message":{"id":"msg_1","model":"claude-haiku-5-5","content":[{"type":"text","text":"a"}],"usage":{"input_tokens":5,"cache_read_input_tokens":900,"output_tokens":7}}}`
	first := writeStream(t, init, message, message, result(domain.HandoffResult{Status: HandoffWaitingPeers, Summary: "Need a review", Messages: []domain.PeerMessage{{To: "reviewer", Content: "Is this sound?"}}}, "0.006", 10))
	peer := writeStream(t, init, result(domain.HandoffResult{Status: domain.HandoffCompleted, Summary: "Sound"}, "0.002", 4))
	// The session has cost 0.010 so far, 0.006 of it before this turn.
	second := writeStream(t, init, result(domain.HandoffResult{Status: domain.HandoffCompleted, Summary: "Finished after review"}, "0.010", 100))
	script := "#!/bin/sh\nprompt=$(cat)\nresume=\nprevious=\nfor argument; do [ \"$previous\" = --resume ] && resume=$argument; previous=$argument; done\n" +
		"case \"$prompt\" in *'# Agent: reviewer'*) cat '" + peer + "'; exit 0;; esac\n" +
		"if [ -n \"$resume\" ]; then cat '" + second + "'; else cat '" + first + "'; fi\n"
	service, spec := replayService(t, domain.RuntimeClaude, script)
	run := startSpec(t, service, spec)
	waitForWorkflowRun(t, service, run.ID, "completed")

	var turns []domain.UsageRecord
	var peers []domain.UsageRecord
	for _, call := range workerCalls(t, service, run.ID) {
		switch call.Kind {
		case domain.CallWorker:
			turns = append(turns, call)
		case domain.CallPeer:
			peers = append(peers, call)
		}
	}
	if len(turns) != 2 || len(peers) != 1 {
		t.Fatalf("turns %+v, peers %+v", turns, peers)
	}
	firstTurn, secondTurn := turns[0], turns[1]
	// The first turn's result replaces its message, repeated or not.
	if firstTurn.Confidence != domain.ConfidenceExact || firstTurn.Usage.ReportedMicros != 6_000 || firstTurn.Usage.OutputTokens != 10 || len(firstTurn.Sources) != 1 {
		t.Fatalf("first turn = %+v", firstTurn)
	}
	if secondTurn.Confidence != domain.ConfidenceDerived || secondTurn.Usage.ReportedMicros != 4_000 || secondTurn.Baseline != firstTurn.ID {
		t.Fatalf("second turn = %+v; want derived, 4,000 µUSD, baseline %d", secondTurn, firstTurn.ID)
	}
	spent := firstTurn.Cost.Micros + secondTurn.Cost.Micros + peers[0].Cost.Micros
	cost, err := TaskCostOf(context.Background(), service, spec.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if cost.Total.BestMicros != spent || cost.Total.Calls != 3 || cost.Total.Confidence.Derived != 1 {
		t.Fatalf("the task's total %+v, want %d µUSD over 3 calls, one derived", cost.Total, spent)
	}
	if peers[0].Runtime == domain.RuntimeClaude && (peers[0].Usage.ReportedMicros != 2_000 || peers[0].Confidence != domain.ConfidenceExact) {
		t.Fatalf("the peer = %+v", peers[0])
	}
}
