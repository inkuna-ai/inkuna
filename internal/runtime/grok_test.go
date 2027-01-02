package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/grok"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
	inkevent "github.com/inkuna-ai/inkuna/pkg/event"
)

func loadGrokFixture(t *testing.T, name string) (state *runState, events []domain.RunEvent, payloads []map[string]any) {
	t.Helper()
	path := filepath.Join("testdata", "grok", name)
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

	rt := NewGrok("grok").(*commandRuntime)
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

func TestGrokCapturedFixtures(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		state, events, payloads := loadGrokFixture(t, "success.jsonl")
		if state.failure != "" || !state.gotResult || !state.acted {
			t.Fatalf("state = failure:%q gotResult:%v acted:%v", state.failure, state.gotResult, state.acted)
		}
		if string(state.output) != `{"ok":true}` {
			t.Fatalf("output = %s", state.output)
		}
		if state.session != "04e170a2-b377-4228-a08d-de7c09ef210a" {
			t.Fatalf("session = %q", state.session)
		}
		if state.model != "grok-4.6" {
			t.Fatalf("model = %q", state.model)
		}
		wantUsage := domain.Usage{
			InputTokens: 10991, CacheReadTokens: 1536, OutputTokens: 40, ReasoningTokens: tokens(35), Turns: 1,
		}
		if !sameUsage(state.usage, wantUsage) || !state.final {
			t.Fatalf("usage = %+v (final %v), want %+v", state.usage, state.final, wantUsage)
		}
		var sawLifecycle, sawMessage, sawComplete bool
		for _, ev := range events {
			if ev.Kind == domain.EventLifecycle && strings.Contains(ev.Summary, "Grok session ready") {
				sawLifecycle = true
			}
			if ev.Kind == domain.EventMessage {
				sawMessage = true
			}
			if ev.Kind == domain.EventComplete {
				sawComplete = true
			}
		}
		if !sawLifecycle || !sawMessage || !sawComplete {
			t.Fatalf("expected lifecycle, message, and complete events, got %#v", events)
		}
		trimmed := make([]map[string]any, len(payloads))
		for index, payload := range payloads {
			trimmed[index] = usageOnly(payload)
		}
		replayed := UsageOfEvents(domain.RuntimeGrok, domain.Usage{}, trimmed)
		if !sameUsage(replayed.Usage, wantUsage) || replayed.Confidence != domain.ConfidenceExact || replayed.Model != "grok-4.6" {
			t.Fatalf("replayed usageOnly = %+v (%s, model %q), want %+v", replayed.Usage, replayed.Confidence, replayed.Model, wantUsage)
		}
	})

	t.Run("tool_call", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadGrokFixture(t, "tool_call.jsonl")
		if state.failure != "" || !state.gotResult || !state.acted {
			t.Fatalf("state = failure:%q gotResult:%v acted:%v", state.failure, state.gotResult, state.acted)
		}
		if string(state.output) != `{"content":"alpha-bravo-charlie"}` {
			t.Fatalf("output = %s", state.output)
		}
		if state.session != "dadefa31-fcb5-4c3b-af70-23d987fdbc2a" || state.model != "grok-4.6" {
			t.Fatalf("session=%q model=%q", state.session, state.model)
		}
		var sawToolCall, sawToolResult bool
		var reads []domain.FileRead
		for _, ev := range events {
			if ev.Kind == domain.EventTool && ev.Tool == "read_file" && strings.Contains(ev.Summary, "/work/sample.txt") {
				sawToolCall = true
			}
			if ev.Kind == domain.EventTool && strings.Contains(ev.Summary, "Grok tool result") {
				sawToolResult = true
			}
			reads = append(reads, ev.Reads...)
		}
		if !sawToolCall || !sawToolResult {
			t.Fatalf("expected read_file call and result in timeline, got %#v", events)
		}
		wantReads := []domain.FileRead{{Tool: "read_file", Paths: []string{"/work/sample.txt"}}}
		if !reflect.DeepEqual(reads, wantReads) {
			t.Fatalf("reads = %#v, want %#v", reads, wantReads)
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadGrokFixture(t, "error.jsonl")
		if state.gotResult || state.acted || state.output != nil {
			t.Fatalf("state = gotResult:%v acted:%v output:%s", state.gotResult, state.acted, state.output)
		}
		if !strings.Contains(state.failure, "Incorrect API key provided") {
			t.Fatalf("failure = %q", state.failure)
		}
		var sawError bool
		for _, ev := range events {
			if ev.Kind == domain.EventError && ev.Code == string(inkevent.CodeRuntimeError) {
				sawError = true
			}
		}
		if !sawError {
			t.Fatalf("expected runtime error event in %#v", events)
		}
	})

	t.Run("unknown_model", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadGrokFixture(t, "unknown_model.jsonl")
		if state.gotResult || state.acted || state.output != nil {
			t.Fatalf("state = gotResult:%v acted:%v output:%s", state.gotResult, state.acted, state.output)
		}
		if !strings.Contains(state.failure, "Cannot use this model: nonexistent-model-xyz") {
			t.Fatalf("failure = %q", state.failure)
		}
		if len(events) != 1 || events[0].Kind != domain.EventError {
			t.Fatalf("events = %#v", events)
		}
	})

	t.Run("denied_dontask", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadGrokFixture(t, "denied_dontask.jsonl")
		if !state.gotResult || !state.refused || state.failure != "" || len(state.output) != 0 {
			t.Fatalf("state = gotResult:%v refused:%v failure:%q output:%s", state.gotResult, state.refused, state.failure, state.output)
		}
		if len(state.denials) != 1 || state.denials[0].Tool != "Edit" || state.denials[0].Detail != "/work/created.txt" {
			t.Fatalf("denials = %+v", state.denials)
		}
		var sawDenied bool
		for _, ev := range events {
			if ev.Kind == domain.EventWarning && ev.Code == string(inkevent.CodePermissionDenied) {
				sawDenied = true
			}
		}
		if !sawDenied {
			t.Fatalf("expected permission denied warning in %#v", events)
		}
	})

	t.Run("denied_rule", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadGrokFixture(t, "denied_rule.jsonl")
		if !state.gotResult || state.failure != "" {
			t.Fatalf("state = gotResult:%v failure:%q", state.gotResult, state.failure)
		}
		deniedWarnings := 0
		for _, ev := range events {
			if ev.Kind == domain.EventWarning && ev.Code == string(inkevent.CodePermissionDenied) {
				deniedWarnings++
			}
		}
		if deniedWarnings != 2 {
			t.Fatalf("permission denied warnings = %d, want 2", deniedWarnings)
		}
	})

	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		state, _, _ := loadGrokFixture(t, "resume.jsonl")
		if state.session != "dadefa31-fcb5-4c3b-af70-23d987fdbc2a" || string(state.output) != `{"content":"alpha-bravo-charlie"}` {
			t.Fatalf("session=%q output=%s", state.session, state.output)
		}
		// Grok reports per-invocation usage on resumed calls, so CallUsage
		// keeps the reported totals without subtracting earlier turns.
		before := domain.Usage{InputTokens: 12278, CacheReadTokens: 15104, OutputTokens: 126, ReasoningTokens: tokens(52), Turns: 2}
		delta, derived := CallUsage(domain.RuntimeGrok, state.usage, before)
		want := domain.Usage{InputTokens: 149, CacheReadTokens: 13696, OutputTokens: 34, ReasoningTokens: tokens(29), Turns: 1}
		if derived || !sameUsage(delta, want) {
			t.Fatalf("resumed CallUsage = %+v (derived %v), want %+v exact", delta, derived, want)
		}
	})

	t.Run("signed_out", func(t *testing.T) {
		t.Parallel()
		state, events, _ := loadGrokFixture(t, "signed_out.jsonl")
		if state.gotResult || state.acted || !strings.Contains(state.failure, "Not signed in") {
			t.Fatalf("state = gotResult:%v acted:%v failure:%q", state.gotResult, state.acted, state.failure)
		}
		if len(events) != 1 || events[0].Kind != domain.EventError {
			t.Fatalf("events = %#v", events)
		}
	})
}

func TestGrokUsageTicksAndIncompleteFlags(t *testing.T) {
	t.Parallel()

	// Exact integer ticks (1 USD = 10^10 ticks -> 126890500 ticks = 12689 µUSD).
	endWithTicks := map[string]any{
		"type":                 "end",
		"stopReason":           "end_turn",
		"num_turns":            float64(3),
		"total_cost_usd":       0.01268905,
		"total_cost_usd_ticks": float64(126890500),
		"usage": map[string]any{
			"input_tokens":                float64(7210),
			"cache_read_input_tokens":     float64(41000),
			"cache_creation_input_tokens": float64(200),
			"output_tokens":               float64(1893),
			"reasoning_tokens":            float64(412),
		},
	}
	usage, ok := ExtractUsage(domain.RuntimeGrok, endWithTicks)
	if !ok {
		t.Fatal("ExtractUsage(endWithTicks) = false, want true")
	}
	want := domain.Usage{
		InputTokens: 7210, CacheReadTokens: 41000, CacheWriteTokens: 200,
		OutputTokens: 1893, ReasoningTokens: tokens(412), ReportedMicros: 12689, Turns: 3,
	}
	if !sameUsage(usage, want) {
		t.Fatalf("usage = %+v, want %+v", usage, want)
	}

	// Partial cost omits ReportedMicros rather than inventing a complete bill.
	endPartial := map[string]any{
		"type":                 "end",
		"stopReason":           "end_turn",
		"cost_is_partial":      true,
		"total_cost_usd_ticks": float64(126890500),
		"usage":                map[string]any{"input_tokens": float64(100), "output_tokens": float64(20)},
	}
	partialUsage, ok := ExtractUsage(domain.RuntimeGrok, endPartial)
	if !ok || partialUsage.ReportedMicros != 0 {
		t.Fatalf("partial cost usage = %+v (ok %v), want ReportedMicros=0", partialUsage, ok)
	}

	// Incomplete usage (e.g. SIGTERM cancel) must not report exact totals.
	endIncomplete := map[string]any{
		"type":                "end",
		"stopReason":          "cancelled",
		"usage_is_incomplete": true,
		"usage":               map[string]any{"input_tokens": float64(100), "output_tokens": float64(20)},
	}
	if _, ok := ExtractUsage(domain.RuntimeGrok, endIncomplete); ok {
		t.Fatal("incomplete end event must not count as exact final usage")
	}

	// Intermediate all-zero usage placeholder lines on the daemon route are skipped.
	zeroMsg := map[string]any{
		"type":  "usage",
		"usage": map[string]any{"input_tokens": float64(0), "output_tokens": float64(0), "cache_read_input_tokens": float64(0), "cache_creation_input_tokens": float64(0)},
	}
	if _, _, ok := ExtractMessageUsage(domain.RuntimeGrok, zeroMsg); ok {
		t.Fatal("all-zero intermediate usage line must be ignored")
	}
}

func TestGrokArgumentsAndCapabilities(t *testing.T) {
	t.Parallel()
	rt := NewGrok("").(*commandRuntime)
	if rt.binary != "grok" {
		t.Fatalf("default binary = %q, want grok", rt.binary)
	}
	caps := rt.Capabilities()
	if caps.Runtime != domain.RuntimeGrok || !caps.ReadOnly || !caps.WorktreeWrite || !caps.StructuredOutput || !caps.Resume || !caps.MCPDisabled || !caps.MCPServers || !caps.ServerSecretsNeedNoCommands {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if !rt.promptOnStdin() {
		t.Fatal("grok passes its prompt on stdin with -p")
	}

	readArgs := rt.arguments(RunRequest{
		WorkingDir:      "/work/repo",
		Prompt:          []byte("inspect the repo"),
		Permission:      domain.PermissionReadOnly,
		Model:           "grok-4.6",
		ReasoningEffort: "low",
		Budget:          domain.Budget{MaxTurns: 6},
	}, "")
	assertNoBypass(t, readArgs)
	for _, want := range []string{"-p", "--output-format", "streaming-json", "--no-auto-update", "--no-memory", "--no-subagents", "--disable-web-search", "--permission-mode", "dontAsk", "--cwd", "/work/repo", "--model", "grok-4.6", "--effort", "low", "--max-turns", "6", "Edit(*)", "Write(*)", "Bash(*)"} {
		if !slices.Contains(readArgs, want) {
			t.Fatalf("readArgs missing %q: %#v", want, readArgs)
		}
	}

	writeArgs := rt.arguments(RunRequest{
		WorkingDir: "/work/repo",
		Prompt:     []byte("fix the bug"),
		Permission: domain.PermissionWorktree,
		Commands:   [][]string{{"go", "test", "./..."}},
		Session:    "sess-123",
	}, "")
	assertNoBypass(t, writeArgs)
	for _, want := range []string{"--resume", "sess-123", "Edit(./**)", "Write(./**)", "Bash(go test ./...)"} {
		if !slices.Contains(writeArgs, want) {
			t.Fatalf("writeArgs missing %q: %#v", want, writeArgs)
		}
	}
	if slices.Contains(writeArgs, "Bash(*)") {
		t.Fatalf("writeArgs with allowed commands must not deny Bash(*): %#v", writeArgs)
	}

	noToolArgs := rt.arguments(RunRequest{
		WorkingDir: "/work/repo",
		Prompt:     []byte("plan"),
		NoTools:    true,
	}, "")
	assertNoBypass(t, noToolArgs)
	for _, want := range []string{"Read(*)", "Grep(*)", "Edit(*)", "Write(*)", "Bash(*)"} {
		if !slices.Contains(noToolArgs, want) {
			t.Fatalf("noToolArgs missing %q: %#v", want, noToolArgs)
		}
	}

	env := rt.environment(RunRequest{})
	if !slices.Contains(env, "GROK_DISABLE_AUTOUPDATER=1") {
		t.Fatalf("environment missing GROK_DISABLE_AUTOUPDATER=1: %#v", env)
	}
}

func assertNoBypass(t *testing.T, args []string) {
	t.Helper()
	for _, arg := range args {
		if bypassArgument(arg) {
			t.Fatalf("argument list contains forbidden bypass flag %q: %#v", arg, args)
		}
	}
}

func TestGrokStartEndToEndWithFakeCLI(t *testing.T) {
	t.Parallel()

	t.Run("success_and_resume", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		argsFile := filepath.Join(dir, "args.txt")
		stdinFile := filepath.Join(dir, "stdin.txt")
		fixture, err := os.ReadFile(filepath.Join("testdata", "grok", "tool_call.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		resumeFixture, err := os.ReadFile(filepath.Join("testdata", "grok", "resume.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		firstFile := filepath.Join(dir, "first.jsonl")
		secondFile := filepath.Join(dir, "second.jsonl")
		if err := os.WriteFile(firstFile, fixture, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secondFile, resumeFixture, 0o600); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\n" +
			"if [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true}'; exit 0; fi\n" +
			"printf '%s\\n' \"$@\" > '" + argsFile + "'\n" +
			"cat > '" + stdinFile + "'\n" +
			"for arg in \"$@\"; do if [ \"$arg\" = \"--resume\" ]; then cat '" + secondFile + "'; exit 0; fi; done\n" +
			"cat '" + firstFile + "'\n"
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), script)

		rt := NewGrok(binary)
		stateDir := t.TempDir()
		var events []domain.RunEvent
		res, err := rt.Start(context.Background(), RunRequest{
			RunID:           "grok-1",
			WorkingDir:      dir,
			Prompt:          []byte("Read sample.txt"),
			Schema:          []byte(`{"type":"object","properties":{"content":{"type":"string"}}}`),
			Permission:      domain.PermissionReadOnly,
			Model:           "grok-4.6",
			ReasoningEffort: "low",
			Resumable:       true,
			StateDir:        stateDir,
			Budget:          domain.Budget{WallTimeSeconds: 10, MaxTurns: 4},
		}, func(ev domain.RunEvent) error {
			events = append(events, ev)
			return nil
		})
		if err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		if string(res.Output) != `{"content":"alpha-bravo-charlie"}` {
			t.Fatalf("Output = %s", res.Output)
		}
		if res.Session != "dadefa31-fcb5-4c3b-af70-23d987fdbc2a" || res.Model != "grok-4.6" || !res.Acted || res.AuthMode != domain.AuthSubscription {
			t.Fatalf("unexpected result metadata: %+v", res)
		}
		stdinBytes, err := os.ReadFile(stdinFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(stdinBytes), "Read sample.txt") || !strings.Contains(string(stdinBytes), "matching this schema") {
			t.Fatalf("stdin prompt missing expected schema instructions: %s", stdinBytes)
		}

		// Resume the session and confirm --resume <sessionId> is passed.
		resumed, err := rt.Start(context.Background(), RunRequest{
			RunID:        "grok-2",
			WorkingDir:   dir,
			Prompt:       []byte("Repeat the file contents"),
			Permission:   domain.PermissionReadOnly,
			Resumable:    true,
			StateDir:     stateDir,
			Session:      res.Session,
			SessionUsage: res.SessionUsage,
			Budget:       domain.Budget{WallTimeSeconds: 10},
		}, func(domain.RunEvent) error { return nil })
		if err != nil {
			t.Fatalf("resumed Start failed: %v", err)
		}
		if string(resumed.Output) != `{"content":"alpha-bravo-charlie"}` {
			t.Fatalf("resumed Output = %s", resumed.Output)
		}
		rawArgs, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawArgs), "--resume\n"+res.Session+"\n") {
			t.Fatalf("resumed args missing --resume %s:\n%s", res.Session, rawArgs)
		}
	})

	t.Run("failure_reports_grok_reason", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fixture, err := os.ReadFile(filepath.Join("testdata", "grok", "unknown_model.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(dir, "out.jsonl")
		if err := os.WriteFile(outFile, fixture, 0o600); err != nil {
			t.Fatal(err)
		}
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\nif [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true}'; exit 0; fi\ncat > /dev/null\ncat '"+outFile+"'\nexit 1\n")
		rt := NewGrok(binary)
		_, err = rt.Start(context.Background(), RunRequest{
			RunID:      "grok-err",
			WorkingDir: dir,
			Prompt:     []byte("hi"),
			Permission: domain.PermissionReadOnly,
			Budget:     domain.Budget{WallTimeSeconds: 10},
		}, func(domain.RunEvent) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "Cannot use this model: nonexistent-model-xyz") {
			t.Fatalf("err = %v, want grok failure message", err)
		}
	})

	t.Run("exit_zero_without_end_event_fails", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\nif [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true}'; exit 0; fi\ncat > /dev/null\nprintf '%s\\n' '{\"type\":\"text\",\"data\":\"partial\"}'\nexit 0\n")
		rt := NewGrok(binary)
		_, err := rt.Start(context.Background(), RunRequest{
			RunID:      "grok-no-end",
			WorkingDir: dir,
			Prompt:     []byte("hi"),
			Permission: domain.PermissionReadOnly,
			Budget:     domain.Budget{WallTimeSeconds: 10},
		}, func(domain.RunEvent) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "without an end event") {
			t.Fatalf("err = %v, want missing end event error", err)
		}
	})

	t.Run("exit_zero_with_non_success_stop_reason_fails", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\nif [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true}'; exit 0; fi\ncat > /dev/null\nprintf '%s\\n' '{\"type\":\"end\",\"stopReason\":\"max_turn_requests\",\"sessionId\":\"s1\"}'\nexit 0\n")
		rt := NewGrok(binary)
		_, err := rt.Start(context.Background(), RunRequest{
			RunID:      "grok-max-turns",
			WorkingDir: dir,
			Prompt:     []byte("hi"),
			Permission: domain.PermissionReadOnly,
			Budget:     domain.Budget{WallTimeSeconds: 10},
		}, func(domain.RunEvent) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "max_turn_requests") {
			t.Fatalf("err = %v, want max_turn_requests failure", err)
		}
	})

	t.Run("timeout_without_end_event_says_so", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\nif [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true}'; exit 0; fi\ncat > /dev/null\nprintf '%s\\n' '{\"type\":\"text\",\"data\":\"still thinking\"}'\nsleep 10\n")
		rt := NewGrok(binary)
		_, err := rt.Start(context.Background(), RunRequest{
			RunID:      "grok-timeout",
			WorkingDir: dir,
			Prompt:     []byte("hi"),
			Permission: domain.PermissionReadOnly,
			Budget:     domain.Budget{WallTimeSeconds: 1},
		}, func(domain.RunEvent) error { return nil })
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "without sending an end event") {
			t.Fatalf("err = %v, want timeout without end event", err)
		}
	})

	t.Run("custom_template_with_grok_output_format", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fixture, err := os.ReadFile(filepath.Join("testdata", "grok", "success.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(dir, "out.jsonl")
		if err := os.WriteFile(outFile, fixture, 0o600); err != nil {
			t.Fatal(err)
		}
		binary := fakecli.Write(t, filepath.Join(dir, "custom-grok"), "#!/bin/sh\ncat > /dev/null\ncat '"+outFile+"'\n")
		rt, err := New(Spec{
			Name:         "my-grok",
			Binary:       binary,
			Stdin:        StdinPrompt,
			Output:       OutputGrok,
			Args:         []string{"-p", "--output-format", "streaming-json"},
			ReadOnlyArgs: []string{"--permission-mode", "dontAsk"},
		})
		if err != nil {
			t.Fatalf("New custom grok template failed: %v", err)
		}
		res, err := rt.Start(context.Background(), RunRequest{
			RunID:      "custom-grok-1",
			WorkingDir: dir,
			Prompt:     []byte("ok"),
			Permission: domain.PermissionReadOnly,
			Budget:     domain.Budget{WallTimeSeconds: 10},
		}, func(domain.RunEvent) error { return nil })
		if err != nil {
			t.Fatalf("custom template Start failed: %v", err)
		}
		if string(res.Output) != `{"ok":true}` {
			t.Fatalf("custom template Output = %s, want {\"ok\":true}", res.Output)
		}
	})
}

func TestGrokSpecValidation(t *testing.T) {
	t.Parallel()
	if err := (Spec{Name: domain.RuntimeGrok, UserMCP: []string{"linear"}}).Validate(); err == nil || !strings.Contains(err.Error(), "userMcp") {
		t.Fatalf("grok with userMcp must be refused: %v", err)
	}
	if err := (Spec{Name: domain.RuntimeGrok, UserConfig: true}).Validate(); err == nil || !strings.Contains(err.Error(), "userConfig") {
		t.Fatalf("grok with userConfig must be refused: %v", err)
	}
	if err := (Spec{
		Name:         "bad-template",
		Binary:       "grok",
		Stdin:        StdinPrompt,
		Output:       OutputGrok,
		ReadOnlyArgs: []string{"--always-approve"},
	}).Validate(); err == nil || !strings.Contains(err.Error(), "permission checks off") {
		t.Fatalf("--always-approve must be refused in custom templates: %v", err)
	}
}

func TestGrokCallSignedOutStopsBeforeTheWorkerStarts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	binary := fakecli.Write(t, filepath.Join(dir, "fake-grok"), "#!/bin/sh\n"+
		"if [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"unauthenticated\",\"isAuthenticated\":false,\"message\":\"Not logged in\"}'; exit 0; fi\n"+
		"touch '"+marker+"'\n")
	_, err := NewGrok(binary).Start(t.Context(), RunRequest{
		RunID: "grok-signed-out", WorkingDir: dir, Prompt: []byte("hi"), Permission: domain.PermissionReadOnly,
		Budget: domain.Budget{WallTimeSeconds: 10},
	}, func(domain.RunEvent) error { return nil })
	if err == nil {
		t.Fatal("a signed-out call started")
	}
	for _, want := range []string{"not signed in", "Connections", "grok login", "--device-auth", "XAI_API_KEY"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the worker was started")
	}

	// With XAI_API_KEY in the worker's environment, whoami reporting
	// unauthenticated still lets the worker start.
	okBinary := fakecli.Write(t, filepath.Join(dir, "fake-grok-key"), "#!/bin/sh\n"+
		"if [ \"$1\" = whoami ]; then printf '%s\\n' '{\"status\":\"unauthenticated\",\"isAuthenticated\":false,\"message\":\"Not logged in\"}'; exit 0; fi\n"+
		"cat > /dev/null\n"+
		grokSucceeds)
	res, err := NewGrok(okBinary).Start(t.Context(), RunRequest{
		RunID: "grok-api-key", WorkingDir: dir, Prompt: []byte("hi"), Permission: domain.PermissionReadOnly,
		Environment: []string{"XAI_API_KEY=xai-declared"}, Budget: domain.Budget{WallTimeSeconds: 10},
	}, func(domain.RunEvent) error { return nil })
	if err != nil || string(res.Output) != `{"status":"completed"}` || res.AuthMode != domain.AuthAPIKey {
		t.Fatalf("XAI_API_KEY call = %+v, %v", res, err)
	}
}

func TestGrokCallOnUnsupportedPlatformStopsBeforeStarting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "invoked")
	binary := fakecli.Write(t, filepath.Join(dir, "fake-grok"), "#!/bin/sh\ntouch '"+marker+"'\nexit 0\n")
	rt := NewGrok(binary).(*commandRuntime)
	rt.grokPlatformCheck = func() error {
		return grok.UnsupportedPlatformError{Reason: "Grok Build does not support Linux with musl libc (such as Alpine); it requires glibc 2.28 or later"}
	}
	_, err := rt.Start(t.Context(), RunRequest{
		RunID: "grok-musl", WorkingDir: dir, Prompt: []byte("hi"), Permission: domain.PermissionReadOnly,
		Budget: domain.Budget{WallTimeSeconds: 10},
	}, func(domain.RunEvent) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "musl libc") || !strings.Contains(err.Error(), "glibc 2.28") {
		t.Fatalf("unsupported platform err = %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("grok binary must never be invoked on an unsupported platform")
	}
}
