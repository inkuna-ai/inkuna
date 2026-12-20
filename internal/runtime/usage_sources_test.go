package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// scanned replays a stream through the scanner Start uses and keeps every
// event it emitted, for a call that resumed a session with the totals
// before when they are not zero.
func scanned(t *testing.T, kind domain.Runtime, stream string, budget int64, before domain.Usage) (*runState, []domain.RunEvent) {
	t.Helper()
	runtime := newPreset(kind, string(kind)).(*commandRuntime)
	events := make(chan domain.RunEvent)
	var emitted []domain.RunEvent
	drained := make(chan struct{})
	go func() {
		for entry := range events {
			emitted = append(emitted, entry)
		}
		close(drained)
	}()
	done := make(chan error, 1)
	state := &runState{before: before}
	runtime.scan(RunRequest{RunID: "fixture", Budget: domain.Budget{MaxOutputBytes: budget}}, strings.NewReader(stream), events, done, state)
	close(events)
	<-drained
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return state, emitted
}

// sourcesOf maps the call's sources back to the emitted events they number.
func sourcesOf(t *testing.T, state *runState, events []domain.RunEvent) []map[string]any {
	t.Helper()
	var payloads []map[string]any
	for _, source := range state.usageSources() {
		index := slices.IndexFunc(events, func(entry domain.RunEvent) bool { return entry.UsageSource == source })
		if index < 0 {
			t.Fatalf("source %d names no emitted event", source)
		}
		payloads = append(payloads, events[index].Payload)
	}
	return payloads
}

func lines(parts ...string) string { return strings.Join(parts, "\n") + "\n" }

const (
	claudeText   = `{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"a"}],"usage":{"input_tokens":3,"cache_creation_input_tokens":900,"output_tokens":5}}}`
	claudeTool   = `{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","name":"Read"}],"usage":{"input_tokens":3,"cache_creation_input_tokens":900,"output_tokens":40}}}`
	claudeNext   = `{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"b"}],"usage":{"input_tokens":2,"cache_read_input_tokens":900,"output_tokens":7}}}`
	claudeResult = `{"type":"result","subtype":"success","num_turns":2,"total_cost_usd":0.01,"usage":{"input_tokens":5,"cache_creation_input_tokens":900,"cache_read_input_tokens":900,"output_tokens":50}}`
)

func TestFinalTotalsAreExactAndTracedToTheirEvent(t *testing.T) {
	t.Parallel()
	state, events := scanned(t, domain.RuntimeClaude, lines(claudeText, claudeTool, claudeNext, claudeResult), 1<<20, domain.Usage{})
	usage, confidence := state.callUsage(domain.RuntimeClaude)
	if confidence != domain.ConfidenceExact || usage.OutputTokens != 50 || usage.ReportedMicros != 10_000 {
		t.Fatalf("usage = %+v, %s", usage, confidence)
	}
	sources := sourcesOf(t, state, events)
	if len(sources) != 1 || sources[0]["type"] != "result" {
		t.Fatalf("sources = %v, want the result alone", sources)
	}
}

func TestACallCutOffIsPartialAndTracedToEachMessage(t *testing.T) {
	t.Parallel()
	state, events := scanned(t, domain.RuntimeClaude, lines(claudeText, claudeTool, claudeNext), 1<<20, domain.Usage{})
	if _, confidence := state.callUsage(domain.RuntimeClaude); confidence != domain.ConfidencePartial {
		t.Fatalf("confidence = %s", confidence)
	}
	// msg_1 counts by its last report, the tool block, not by its first.
	sources := sourcesOf(t, state, events)
	if len(sources) != 2 {
		t.Fatalf("sources = %v", sources)
	}
	first, _ := sources[0]["message"].(map[string]any)
	content, _ := first["content"].([]any)
	block, _ := content[0].(map[string]any)
	if block["type"] != "tool_use" {
		t.Fatalf("msg_1's source is %v, want its last report", first)
	}
}

func TestCopilotIsTracedToItsMessagesAndItsResult(t *testing.T) {
	t.Parallel()
	stream := lines(
		`{"type":"assistant.message","data":{"messageId":"m1","content":"a","outputTokens":40}}`,
		`{"type":"assistant.message","data":{"messageId":"m2","content":"b","outputTokens":12}}`,
		`{"type":"result","usage":{"premiumRequests":0.33}}`,
	)
	state, events := scanned(t, domain.RuntimeCopilot, stream, 1<<20, domain.Usage{})
	usage, confidence := state.callUsage(domain.RuntimeCopilot)
	if confidence != domain.ConfidenceExact || usage.OutputTokens != 52 || usage.PremiumMilli != 330 {
		t.Fatalf("usage = %+v, %s", usage, confidence)
	}
	if sources := sourcesOf(t, state, events); len(sources) != 3 || sources[2]["type"] != "result" {
		t.Fatalf("sources = %v", sources)
	}
}

func TestAResumedSessionsFiguresAreDerived(t *testing.T) {
	t.Parallel()
	before := domain.Usage{InputTokens: 1000, OutputTokens: 10, ReasoningTokens: tokens(4)}
	stream := lines(`{"type":"turn.completed","usage":{"input_tokens":3000,"cached_input_tokens":900,"output_tokens":30,"reasoning_output_tokens":12}}`)
	state, _ := scanned(t, domain.RuntimeCodex, stream, 1<<20, before)
	usage, confidence := state.callUsage(domain.RuntimeCodex)
	if want := (domain.Usage{InputTokens: 1100, CacheReadTokens: 900, OutputTokens: 20, ReasoningTokens: tokens(8)}); confidence != domain.ConfidenceDerived || !sameUsage(usage, want) {
		t.Fatalf("usage = %+v, %s; want %+v derived", usage, confidence, want)
	}
	// Without what the session had reasoned before, the call's own
	// reasoning is not known, rather than the session's taken for it.
	state, _ = scanned(t, domain.RuntimeCodex, stream, 1<<20, domain.Usage{InputTokens: 1000, OutputTokens: 10})
	if usage, _ := state.callUsage(domain.RuntimeCodex); usage.ReasoningTokens != nil || usage.OutputTokens != 20 {
		t.Fatalf("usage after a session kept without reasoning = %+v", usage)
	}
	// The same totals with nothing before them are the call's own.
	state, _ = scanned(t, domain.RuntimeCodex, stream, 1<<20, domain.Usage{})
	if _, confidence := state.callUsage(domain.RuntimeCodex); confidence != domain.ConfidenceExact {
		t.Fatalf("a new session's call is %s", confidence)
	}
}

func TestACallThatReportedNothingHasNoFigures(t *testing.T) {
	t.Parallel()
	state, _ := scanned(t, domain.RuntimeCodex, lines(`{"type":"thread.started","thread_id":"t"}`, `{"type":"item.completed","item":{"type":"agent_message","text":"hi"}}`), 1<<20, domain.Usage{})
	if usage, confidence := state.callUsage(domain.RuntimeCodex); confidence != domain.ConfidenceNone || usage != (domain.Usage{}) || len(state.usageSources()) != 0 {
		t.Fatalf("usage = %+v, %s, sources %v", usage, confidence, state.usageSources())
	}
}

func TestUsageEventsAreKeptPastTheOutputBudget(t *testing.T) {
	t.Parallel()
	// The first message alone outruns the budget, so the rest of the
	// transcript is not stored, but the events the figures come from are.
	state, events := scanned(t, domain.RuntimeClaude, lines(claudeText, claudeTool, claudeNext, claudeResult), 64, domain.Usage{})
	sources := sourcesOf(t, state, events)
	if len(sources) != 1 || sources[0]["type"] != "result" {
		t.Fatalf("sources = %v", sources)
	}
	for _, entry := range events {
		if entry.UsageSource > 1 {
			message, _ := entry.Payload["message"].(map[string]any)
			if _, ok := message["content"]; ok {
				t.Fatalf("an event past the budget kept what the model wrote: %v", entry.Payload)
			}
		}
	}
}

func TestALongEventKeepsItsUsageWhole(t *testing.T) {
	t.Parallel()
	long := `{"type":"assistant","message":{"id":"msg_9","model":"claude-opus-5-5","content":[{"type":"text","text":"` + strings.Repeat("x", 20<<10) + `"}],"usage":{"input_tokens":7,"output_tokens":9000}}}`
	state, events := scanned(t, domain.RuntimeClaude, lines(long), 1<<20, domain.Usage{})
	sources := sourcesOf(t, state, events)
	message, _ := sources[0]["message"].(map[string]any)
	usage, _ := message["usage"].(map[string]any)
	if usage["output_tokens"] != float64(9000) || message["id"] != "msg_9" {
		t.Fatalf("the stored event lost its usage: %v", sources[0])
	}
	if _, ok := message["content"]; ok {
		t.Fatal("the cut payload kept the content it could not hold")
	}
}

func TestRecordedStreamsReportTheirConfidence(t *testing.T) {
	t.Parallel()
	for kind, want := range map[domain.Runtime]string{domain.RuntimeClaude: domain.ConfidenceExact, domain.RuntimeCodex: domain.ConfidenceExact, domain.RuntimeCopilot: domain.ConfidenceExact} {
		data, err := os.ReadFile(filepath.Join("testdata", "usage", string(kind)+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		state, events := scanned(t, kind, string(data), 1<<20, domain.Usage{})
		if _, confidence := state.callUsage(kind); confidence != want {
			t.Errorf("%s confidence = %s, want %s", kind, confidence, want)
		}
		if len(sourcesOf(t, state, events)) == 0 {
			t.Errorf("%s has no sources", kind)
		}
	}
	// A recorded Claude stream that stopped before its result is partial.
	data, err := os.ReadFile(filepath.Join("testdata", "reads", "claude.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if state, _ := scanned(t, domain.RuntimeClaude, string(data), 1<<20, domain.Usage{}); state.usageSources() == nil {
		t.Fatal("the cut-off stream has no sources")
	} else if _, confidence := state.callUsage(domain.RuntimeClaude); confidence != domain.ConfidencePartial {
		t.Fatalf("cut-off confidence = %s", confidence)
	}
}

func TestUsageIsReadAgainFromStoredPayloads(t *testing.T) {
	t.Parallel()
	payload := func(line string) map[string]any { return decode(t, line) }
	// A crash stopped the call after two messages, between which the step
	// stored a payload that carried nothing, and one cut to nothing.
	stored := []map[string]any{
		payload(`{"type":"system","subtype":"init","model":"claude-opus-5-5","apiKeySource":"none"}`),
		payload(claudeText), payload(claudeTool), nil, payload(claudeNext),
	}
	read := UsageOfEvents(domain.RuntimeClaude, domain.Usage{}, stored)
	if want := (domain.Usage{InputTokens: 5, CacheWriteTokens: 900, CacheReadTokens: 900, OutputTokens: 47, Turns: 2}); read.Usage != want || read.Confidence != domain.ConfidencePartial {
		t.Fatalf("read = %+v, want %+v partial", read, want)
	}
	if !slices.Equal(read.Sources, []int{2, 4}) || read.Model != "claude-opus-5-5" || read.AuthMode != domain.AuthSubscription {
		t.Fatalf("sources %v, model %q, sign-in %q", read.Sources, read.Model, read.AuthMode)
	}
	// Its totals, had they been stored, replace the messages; a resumed
	// session's cost before is taken off them.
	read = UsageOfEvents(domain.RuntimeClaude, domain.Usage{ReportedMicros: 4_000}, append(stored, payload(claudeResult)))
	if read.Usage.ReportedMicros != 6_000 || read.Usage.OutputTokens != 50 || read.Confidence != domain.ConfidenceDerived || !slices.Equal(read.Sources, []int{5}) {
		t.Fatalf("read with totals = %+v", read)
	}
	if read := UsageOfEvents(domain.RuntimeCodex, domain.Usage{}, nil); read.Confidence != domain.ConfidenceNone || read.Sources != nil {
		t.Fatalf("nothing stored = %+v", read)
	}
}
