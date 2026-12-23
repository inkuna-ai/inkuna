package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
	inkevent "github.com/inkuna-ai/inkuna/pkg/event"
)

func loadAntigravityFixture(t *testing.T, name string) (state *runState, events []domain.RunEvent, payloads []map[string]any) {
	t.Helper()
	path := filepath.Join("testdata", "antigravity", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for scanner.Scan() {
		var payload map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &payload); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		payloads = append(payloads, payload)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}

	rt := NewAntigravity("agy").(*commandRuntime)
	ch := make(chan domain.RunEvent)
	done := make(chan error, 1)
	drained := make(chan struct{})
	go func() {
		for entry := range ch {
			events = append(events, entry)
		}
		close(drained)
	}()
	state = &runState{}
	rt.scan(RunRequest{RunID: "fixture-" + name, Budget: domain.Budget{MaxOutputBytes: 1 << 20}}, strings.NewReader(string(data)), ch, done, state)
	close(ch)
	<-drained
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return state, events, payloads
}

func TestAntigravityCapturedFixtures(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		state, events, payloads := loadAntigravityFixture(t, "success.jsonl")
		if state.failure != "" || !state.gotResult || !state.acted {
			t.Fatalf("state = failure:%q gotResult:%v acted:%v", state.failure, state.gotResult, state.acted)
		}
		if string(state.output) != `{"status":"completed","summary":"ok"}` {
			t.Fatalf("output = %s", state.output)
		}
		if state.session != "caa55ef5-6864-4141-a327-d65b30b88bfb" {
			t.Fatalf("session = %q", state.session)
		}
		if state.model != "gemini-4-carbon-low" {
			t.Fatalf("model = %q", state.model)
		}
		wantUsage := domain.Usage{
			InputTokens: 14943, CacheReadTokens: 10427, OutputTokens: 33, ReasoningTokens: tokens(0), Turns: 2,
		}
		if !sameUsage(state.usage, wantUsage) || !state.final {
			t.Fatalf("usage = %+v (final %v), want %+v", state.usage, state.final, wantUsage)
		}
		var sawMessage, sawComplete bool
		for _, ev := range events {
			if ev.Kind == domain.EventMessage && strings.Contains(ev.Summary, "completed") {
				sawMessage = true
			}
			if ev.Kind == domain.EventComplete {
				sawComplete = true
			}
		}
		if !sawMessage || !sawComplete {
			t.Fatalf("expected message and complete events, got %#v", events)
		}
		// Trimming payloads to usageOnly must preserve the usage object and totals.
		trimmed := make([]map[string]any, len(payloads))
		for index, payload := range payloads {
			trimmed[index] = usageOnly(payload)
		}
		replayed := UsageOfEvents(domain.RuntimeAntigravity, domain.Usage{}, trimmed)
		if !sameUsage(replayed.Usage, wantUsage) || replayed.Confidence != domain.ConfidenceExact {
			t.Fatalf("replayed usageOnly = %+v (%s), want %+v", replayed.Usage, replayed.Confidence, wantUsage)
		}
	})

	t.Run("tool_call", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadAntigravityFixture(t, "tool_call.jsonl")
		if state.failure != "" || !state.gotResult || !state.acted {
			t.Fatalf("state = failure:%q gotResult:%v acted:%v", state.failure, state.gotResult, state.acted)
		}
		if string(state.output) != `{"content":"hello world"}` {
			t.Fatalf("output = %s", state.output)
		}
		var sawToolCall, sawToolResult bool
		var reads []domain.FileRead
		for _, ev := range events {
			if ev.Kind == domain.EventTool && ev.Tool == "read_file" && strings.Contains(ev.Summary, "/work/bakery/note.txt") {
				sawToolCall = true
			}
			if ev.Kind == domain.EventTool && ev.Tool == "read_file" && strings.Contains(ev.Summary, "tool result") {
				sawToolResult = true
			}
			reads = append(reads, ev.Reads...)
		}
		if !sawToolCall || !sawToolResult {
			t.Fatalf("expected read_file call and result in timeline, got %#v", events)
		}
		wantReads := []domain.FileRead{{Tool: "read_file", Paths: []string{"/work/bakery/note.txt"}}}
		if !reflect.DeepEqual(reads, wantReads) {
			t.Fatalf("reads = %#v, want %#v", reads, wantReads)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadAntigravityFixture(t, "error.jsonl")
		if !state.gotResult || state.acted || state.output != nil {
			t.Fatalf("state = gotResult:%v acted:%v output:%s", state.gotResult, state.acted, state.output)
		}
		if state.failure != `conversation "nonexistent-conv-id" not found` {
			t.Fatalf("failure = %q", state.failure)
		}
		if len(events) != 1 || events[0].Kind != domain.EventError || events[0].Code != string(inkevent.CodeRuntimeError) {
			t.Fatalf("events = %#v", events)
		}
	})

	t.Run("unknown_model", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadAntigravityFixture(t, "unknown_model.jsonl")
		if !state.gotResult || state.acted || state.output != nil {
			t.Fatalf("state = gotResult:%v acted:%v output:%s", state.gotResult, state.acted, state.output)
		}
		if !strings.Contains(state.failure, "nonexistent-model-xyz is not recognized") {
			t.Fatalf("failure = %q", state.failure)
		}
		if len(events) != 1 || events[0].Kind != domain.EventError {
			t.Fatalf("events = %#v", events)
		}
	})

	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		state, _, _ := loadAntigravityFixture(t, "resume.jsonl")
		if state.session != "9fcf9127-f051-42c5-9a24-307ef8475479" || string(state.output) != `{"status":"completed","summary":"ok"}` {
			t.Fatalf("session=%q output=%s", state.session, state.output)
		}
		// Totals from the first turn of this conversation before resuming.
		before := domain.Usage{InputTokens: 17850, CacheReadTokens: 22954, OutputTokens: 226, ReasoningTokens: tokens(0), Turns: 2}
		delta, derived := CallUsage(domain.RuntimeAntigravity, state.usage, before)
		wantDelta := domain.Usage{InputTokens: 2326, CacheReadTokens: 11701, OutputTokens: 23, ReasoningTokens: tokens(0), Turns: 1}
		if !derived || !sameUsage(delta, wantDelta) {
			t.Fatalf("resumed CallUsage = %+v (derived %v), want %+v derived", delta, derived, wantDelta)
		}
	})

	t.Run("denied_tool", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadAntigravityFixture(t, "denied.jsonl")
		if !state.gotResult || state.failure != "" {
			t.Fatalf("state = gotResult:%v failure:%q", state.gotResult, state.failure)
		}
		var sawToolWarning bool
		for _, ev := range events {
			if ev.Kind == domain.EventWarning && ev.Code == string(inkevent.CodeToolFailed) && ev.Tool == "write_file" && strings.Contains(ev.Summary, "deny rule") {
				sawToolWarning = true
			}
			if len(ev.Reads) > 0 {
				t.Fatalf("denied write must not record reads: %#v", ev.Reads)
			}
		}
		if !sawToolWarning {
			t.Fatalf("expected tool failed warning in %#v", events)
		}
	})

	t.Run("thinking_tokens", func(t *testing.T) {
		t.Parallel()
		state, _, _ := loadAntigravityFixture(t, "thinking.jsonl")
		want := domain.Usage{InputTokens: 12612, OutputTokens: 216, ReasoningTokens: tokens(201), Turns: 1}
		if !sameUsage(state.usage, want) || string(state.output) != `{"ok":true}` {
			t.Fatalf("usage=%+v output=%s", state.usage, state.output)
		}
	})
}

func TestAntigravityArgumentsAndCapabilities(t *testing.T) {
	t.Parallel()
	rt := NewAntigravity("").(*commandRuntime)
	if rt.binary != "agy" {
		t.Fatalf("default binary = %q, want agy", rt.binary)
	}
	caps := rt.Capabilities()
	if caps.Runtime != domain.RuntimeAntigravity || !caps.ReadOnly || !caps.WorktreeWrite || !caps.StructuredOutput || !caps.Resume || caps.MCPDisabled || caps.MCPServers {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if rt.promptOnStdin() {
		t.Fatal("antigravity passes its prompt via -p=..., not stdin")
	}

	readArgs := rt.arguments(RunRequest{
		Prompt:          []byte("- check the repo"),
		Schema:          []byte(`{"type":"object"}`),
		Permission:      domain.PermissionReadOnly,
		Model:           "gemini-4-carbon",
		ReasoningEffort: "low",
	}, "/tmp/schema.json")
	if !containsPair(readArgs, "--output-format", "stream-json") ||
		!containsPair(readArgs, "--mode", "accept-edits") ||
		!contains(readArgs, "--disable-slash-commands") ||
		!containsPair(readArgs, "--json-schema", "/tmp/schema.json") ||
		!containsPair(readArgs, "--model", "gemini-4-carbon") ||
		!containsPair(readArgs, "--effort", "low") ||
		!containsPair(readArgs, "--settings", `{"permissions":{"deny":["write_file(*)","command(*)"]},"toolPermission":"request-review"}`) ||
		!contains(readArgs, "-p=- check the repo") {
		t.Fatalf("read-only args = %v", readArgs)
	}

	writeArgs := rt.arguments(RunRequest{
		Prompt:          []byte("implement feature"),
		Schema:          []byte(`{"type":"object"}`),
		Permission:      domain.PermissionWorktree,
		Session:         "conv-123",
		Model:           "gemini-4-neon",
		ReasoningEffort: "high",
	}, "/tmp/schema.json")
	if !containsPair(writeArgs, "--mode", "accept-edits") ||
		!containsPair(writeArgs, "--conversation", "conv-123") ||
		!containsPair(writeArgs, "--settings", `{"permissions":{"deny":["command(*)"]},"toolPermission":"request-review"}`) {
		t.Fatalf("write args = %v", writeArgs)
	}

	noToolArgs := rt.arguments(RunRequest{
		Prompt:     []byte("plan"),
		Permission: domain.PermissionReadOnly,
		Commands:   [][]string{{"go", "test", "./..."}},
		NoTools:    true,
	}, "/tmp/schema.json")
	if !containsPair(noToolArgs, "--settings", `{"permissions":{"deny":["read_file(*)","write_file(*)","command(*)"]},"toolPermission":"request-review"}`) {
		t.Fatalf("no-tools args = %v", noToolArgs)
	}

	// Explicitly approved commands and grants become anchored regex allow rules,
	// with toolPermission pinned to request-review, regex metacharacters
	// escaped, and read-only write deny preserved.
	readCmdArgs := rt.arguments(RunRequest{
		Prompt:     []byte("run tests"),
		Permission: domain.PermissionReadOnly,
		Commands:   [][]string{{"go", "test", "./..."}},
		Grants:     []domain.PermissionGrant{{Command: "golangci-lint run"}, {Command: "rm -rf build/*"}},
	}, "")
	wantReadCmd := `{"permissions":{"allow":["command(regex:^go test \\./\\.\\.\\.$)","command(regex:^golangci-lint run$)"],"deny":["write_file(*)"]},"toolPermission":"request-review"}`
	if !containsPair(readCmdArgs, "--settings", wantReadCmd) {
		t.Fatalf("read-only command args = %v\nwant --settings %s", readCmdArgs, wantReadCmd)
	}

	writeCmdArgs := rt.arguments(RunRequest{
		Prompt:     []byte("build and test"),
		Permission: domain.PermissionWorktree,
		Commands:   [][]string{{"go", "test", "./..."}},
	}, "")
	wantWriteCmd := `{"permissions":{"allow":["command(regex:^go test \\./\\.\\.\\.$)"]},"toolPermission":"request-review"}`
	if !containsPair(writeCmdArgs, "--settings", wantWriteCmd) {
		t.Fatalf("worktree command args = %v\nwant --settings %s", writeCmdArgs, wantWriteCmd)
	}

	// Never emit a permission bypass or auto mode.
	for _, arg := range append(append(append(append(readArgs, writeArgs...), noToolArgs...), readCmdArgs...), writeCmdArgs...) {
		if strings.EqualFold(arg, "--dangerously-skip-permissions") || strings.EqualFold(arg, "always-proceed") || arg == "auto" {
			t.Fatalf("unsafe antigravity argument: %q", arg)
		}
	}

	// UserConfig opt-in leaves slash commands enabled.
	withUserConfig := adapter(t, Spec{Name: domain.RuntimeAntigravity, UserConfig: true})
	if args := withUserConfig.arguments(RunRequest{Prompt: []byte("hi"), Permission: domain.PermissionReadOnly}, ""); contains(args, "--disable-slash-commands") {
		t.Fatalf("userConfig should allow slash commands: %v", args)
	}

	// UserMCP and granted MCPServers are refused until MCP support lands.
	if err := (Spec{Name: domain.RuntimeAntigravity, UserMCP: []string{"notes"}}).Validate(); err == nil {
		t.Fatal("userMcp must be refused on antigravity until supported")
	}
	if _, err := rt.Start(t.Context(), RunRequest{
		RunID: "mcp-run", WorkingDir: t.TempDir(), Prompt: []byte("hi"), Permission: domain.PermissionReadOnly,
		Budget: domain.Budget{WallTimeSeconds: 5}, MCPServers: []MCPServer{{Name: "docs", URL: "https://example.com/mcp"}},
	}, func(domain.RunEvent) error { return nil }); err == nil || !strings.Contains(err.Error(), "MCP") {
		t.Fatalf("expected MCP refusal, got %v", err)
	}
}

func TestAntigravityRunsAndShowsTextAndTools(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile(filepath.Join("testdata", "antigravity", "tool_call.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fixturePath := filepath.Join(dir, "stream.jsonl")
	if err := os.WriteFile(fixturePath, fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := fakecli.Write(t, filepath.Join(dir, "fake-agy"), "#!/bin/sh\ncat '"+fixturePath+"'\n")
	var events []domain.RunEvent
	result, err := NewAntigravity(binary).Start(t.Context(), RunRequest{
		RunID: "agy-run", WorkingDir: dir, Prompt: []byte("read note.txt"),
		Schema: []byte(`{"type":"object"}`), Permission: domain.PermissionReadOnly,
		Model: "gemini-4-carbon-low", ReasoningEffort: "low", Resumable: true,
		Budget: domain.Budget{WallTimeSeconds: 5, MaxOutputBytes: 64 << 10},
	}, func(ev domain.RunEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Output) != `{"content":"hello world"}` {
		t.Fatalf("output = %s", result.Output)
	}
	if result.Session != "67a7716c-8c9b-43d8-9e12-740f59cb6692" || result.Model != "gemini-4-carbon-low" || !result.Acted {
		t.Fatalf("result = %+v", result)
	}
	var sawText, sawTool, sawComplete bool
	for _, ev := range events {
		sawText = sawText || (ev.Kind == domain.EventMessage && strings.Contains(ev.Summary, "hello world"))
		sawTool = sawTool || (ev.Kind == domain.EventTool && ev.Tool == "read_file")
		sawComplete = sawComplete || ev.Kind == domain.EventComplete
	}
	if !sawText || !sawTool || !sawComplete {
		t.Fatalf("missing timeline events (text=%v tool=%v complete=%v): %#v", sawText, sawTool, sawComplete, events)
	}
}

func TestAntigravityNonSuccessOrMissingResultFails(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		lines      string
		wantSubstr string
	}{
		"ERROR status exits 0": {
			lines:      `'{"event":"result","result":{"conversation_id":"c1","status":"ERROR","error":"invalid api_key=sk-secret","finished_reason":"error"}}'`,
			wantSubstr: "invalid api_key=[REDACTED]",
		},
		"CANCELED status exits 0": {
			lines:      `'{"event":"result","result":{"conversation_id":"c1","status":"CANCELED","error":"interrupted","finished_reason":"canceled"}}'`,
			wantSubstr: "interrupted",
		},
		"INTERRUPTED without error message": {
			lines:      `'{"event":"result","result":{"conversation_id":"c1","status":"INTERRUPTED","finished_reason":"signal"}}'`,
			wantSubstr: "INTERRUPTED (signal)",
		},
		"WAITING status exits 0": {
			lines:      `'{"event":"result","result":{"conversation_id":"c1","status":"WAITING"}}'`,
			wantSubstr: "WAITING",
		},
		"empty status exits 0": {
			lines:      `'{"event":"result","result":{"conversation_id":"c1","status":""}}'`,
			wantSubstr: "antigravity reported an error",
		},
		"no result event exits 0": {
			lines:      `'{"event":"init","conversation_id":"c1","init":{"model":"gemini-4-carbon-low"}}' '{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"{\"ok\":true}","usage":{"input_tokens":10,"output_tokens":5}}}'`,
			wantSubstr: "exited without a result event",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			binary := fakecli.Write(t, filepath.Join(dir, "fake-agy"), "#!/bin/sh\nprintf '%s\\n' "+tc.lines+"\nexit 0\n")
			result, err := NewAntigravity(binary).Start(t.Context(), RunRequest{
				RunID: "agy-fail", WorkingDir: dir, Prompt: []byte("test"), Permission: domain.PermissionReadOnly,
				Budget: domain.Budget{WallTimeSeconds: 5, MaxOutputBytes: 4096},
			}, func(domain.RunEvent) error { return nil })
			if err == nil || Outcome(err) != domain.OutcomeFailed {
				t.Fatalf("expected failure, got err=%v", err)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
			}
			if strings.Contains(err.Error(), "sk-secret") {
				t.Fatalf("secret leaked into error: %q", err.Error())
			}
			if result.Output != nil {
				t.Fatalf("failed run must not return output: %s", result.Output)
			}
		})
	}
}

func TestAntigravityHangWithoutResultTimesOutClearly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		`printf '%s\n' '{"event":"init","conversation_id":"c-hang","init":{"model":"gemini-4-carbon-low"}}' '{"event":"step_update","step_update":{"conversation_id":"c-hang","step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"partial answer","usage":{"input_tokens":100,"output_tokens":20,"thinking_tokens":5}}}'` + "\n" +
		"exec sleep 30\n"
	binary := fakecli.Write(t, filepath.Join(dir, "fake-agy-hang"), script)
	result, err := NewAntigravity(binary).Start(t.Context(), RunRequest{
		RunID: "agy-hang", WorkingDir: dir, Prompt: []byte("test"), Permission: domain.PermissionReadOnly,
		Budget: domain.Budget{WallTimeSeconds: 1, MaxOutputBytes: 4096},
	}, func(domain.RunEvent) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || Outcome(err) != domain.OutcomeTimedOut {
		t.Fatalf("expected timeout, got %v", err)
	}
	if !strings.Contains(err.Error(), "without sending a result event") {
		t.Fatalf("timeout error should explain missing result event, got %q", err.Error())
	}
	wantPartial := domain.Usage{InputTokens: 100, OutputTokens: 20, ReasoningTokens: tokens(5), Turns: 1}
	if !sameUsage(result.Usage, wantPartial) || result.Confidence != domain.ConfidencePartial || !result.Acted {
		t.Fatalf("partial result = %+v", result)
	}
}

func TestAntigravityResumeContinuesConversation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Echoes the --conversation flag if given, otherwise starts "conv-first".
	script := "#!/bin/sh\nconv=conv-first\nresumed=0\n" +
		"while [ $# -gt 0 ]; do if [ \"$1\" = --conversation ]; then conv=$2; resumed=1; fi; shift; done\n" +
		"if [ \"$resumed\" = 0 ]; then\n" +
		"  printf '%s\\n' '{\"event\":\"init\",\"conversation_id\":\"conv-first\",\"init\":{\"model\":\"gemini-4-carbon-low\"}}' '{\"event\":\"result\",\"result\":{\"conversation_id\":\"conv-first\",\"status\":\"SUCCESS\",\"structured_output\":{\"turn\":1},\"num_turns\":1,\"usage\":{\"input_tokens\":1000,\"output_tokens\":20,\"thinking_tokens\":0,\"cache_read_tokens\":0}}}'\n" +
		"else\n" +
		"  printf '%s\\n' \"{\\\"event\\\":\\\"init\\\",\\\"conversation_id\\\":\\\"$conv\\\",\\\"init\\\":{\\\"model\\\":\\\"gemini-4-carbon-low\\\"}}\" \"{\\\"event\\\":\\\"result\\\",\\\"result\\\":{\\\"conversation_id\\\":\\\"$conv\\\",\\\"status\\\":\\\"SUCCESS\\\",\\\"structured_output\\\":{\\\"turn\\\":2},\\\"num_turns\\\":2,\\\"usage\\\":{\\\"input_tokens\\\":1400,\\\"output_tokens\\\":50,\\\"thinking_tokens\\\":10,\\\"cache_read_tokens\\\":800}}}\"\n" +
		"fi\n"
	binary := fakecli.Write(t, filepath.Join(dir, "fake-agy"), script)
	rt := NewAntigravity(binary)
	sink := func(domain.RunEvent) error { return nil }

	req := RunRequest{
		RunID: "agy-t1", WorkingDir: dir, Prompt: []byte("first"), Schema: []byte(`{"type":"object"}`),
		Permission: domain.PermissionReadOnly, Resumable: true, Budget: domain.Budget{WallTimeSeconds: 5, MaxOutputBytes: 4096},
	}
	first, err := rt.Start(t.Context(), req, sink)
	if err != nil || first.Session != "conv-first" || string(first.Output) != `{"turn":1}` {
		t.Fatalf("first run = %+v, %v", first, err)
	}

	req.RunID, req.Prompt, req.Session, req.SessionUsage = "agy-t2", []byte("second"), first.Session, first.SessionUsage
	second, err := rt.Start(t.Context(), req, sink)
	if err != nil || second.Session != "conv-first" || string(second.Output) != `{"turn":2}` {
		t.Fatalf("resumed run = %+v, %v", second, err)
	}
	wantDelta := domain.Usage{InputTokens: 400, CacheReadTokens: 800, OutputTokens: 30, ReasoningTokens: tokens(10), Turns: 1}
	if !sameUsage(second.Usage, wantDelta) || second.Confidence != domain.ConfidenceDerived {
		t.Fatalf("resumed usage = %+v (%s), want %+v derived", second.Usage, second.Confidence, wantDelta)
	}
}

func TestCustomAgyTemplateStillWorks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	binary := fakecli.Write(t, filepath.Join(dir, "custom-agy"), "#!/bin/sh\nprintf '%s\\n' '{\"summary\":\"from template\"}'\n")
	spec := Spec{
		Name: "agy", Binary: binary, Stdin: StdinNone, Output: OutputText,
		Args:         []string{"-p={prompt}", "--model", "{model}"},
		ReadOnlyArgs: []string{"--mode", "plan"},
	}
	rt, err := New(spec)
	if err != nil {
		t.Fatalf("declaring custom runtime named agy failed: %v", err)
	}
	if rt.Capabilities().WorktreeWrite || rt.Capabilities().Resume {
		t.Fatalf("custom agy template should keep template capabilities: %+v", rt.Capabilities())
	}
	result, err := rt.Start(t.Context(), RunRequest{
		RunID: "custom-agy", WorkingDir: dir, Prompt: []byte("hello"), Permission: domain.PermissionReadOnly,
		Budget: domain.Budget{WallTimeSeconds: 5, MaxOutputBytes: 4096},
	}, func(domain.RunEvent) error { return nil })
	if err != nil || string(result.Output) != `{"summary":"from template"}` {
		t.Fatalf("custom agy run = %+v, %v", result, err)
	}
}

func TestAntigravityExtractReads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload string
		want    []domain.FileRead
	}{
		{
			"done view_file",
			`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"view_file","tool_info":{"parameters":{"AbsolutePath":"/work/docs/a.md"}}}}`,
			[]domain.FileRead{{Tool: "view_file", Paths: []string{"/work/docs/a.md"}}},
		},
		{
			"active read_file ignored so reads are not doubled",
			`{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"read_file","tool_info":{"parameters":{"Path":"/work/docs/a.md"}}}}`,
			nil,
		},
		{
			"done grep_search",
			`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"grep_search","tool_info":{"parameters":{"SearchPath":"docs"}}}}`,
			[]domain.FileRead{{Tool: "grep_search", Paths: []string{"docs"}}},
		},
		{
			"done run_command shell read",
			`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"cat guide.md","Cwd":"docs"}}}}`,
			[]domain.FileRead{{Tool: "shell:cat", Paths: []string{"docs/guide.md"}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ExtractReads(domain.RuntimeAntigravity, decode(t, tc.payload))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ExtractReads = %#v, want %#v", got, tc.want)
			}
		})
	}
}
