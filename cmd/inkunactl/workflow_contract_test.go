package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

var updateContractGolden = flag.Bool("update-contract-golden", false, "rewrite workflow contract golden fixtures")

func TestWorkflowStatusesMapOneToOneToExitCodes(t *testing.T) {
	t.Parallel()
	want := map[workflowStatus]int{
		statusOK:         exitOK,
		statusFailed:     exitFailed,
		statusInvalid:    exitInvalid,
		statusCancelled:  exitCancelled,
		statusPaused:     exitPaused,
		statusNeedsInput: exitNeedsInput,
		statusTimedOut:   exitTimedOut,
	}
	seenCodes := map[int]workflowStatus{}
	for _, status := range workflowStatuses() {
		code := status.exitCode()
		if code != want[status] {
			t.Errorf("status %q exitCode = %d, want %d", status, code, want[status])
		}
		if prev, dup := seenCodes[code]; dup {
			t.Errorf("exit code %d shared by %q and %q", code, prev, status)
		}
		seenCodes[code] = status
	}
	if len(seenCodes) != len(want) {
		t.Fatalf("workflowStatuses() covered %d statuses, want %d", len(seenCodes), len(want))
	}
}

func TestClassifyWorkflowErrorCoversAllEngineAndCLICases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		err        error
		wantStatus workflowStatus
		wantExit   int
		wantCode   string
		wantPolicy string
	}{
		{
			name:       "refusal invalid",
			err:        &pkgengine.Refusal{Code: pkgengine.RefusalInvalid, Reason: "bad stage"},
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "invalid",
		},
		{
			name:       "refusal state",
			err:        &pkgengine.Refusal{Code: pkgengine.RefusalState, Reason: "already used"},
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "state",
		},
		{
			name:       "refusal policy",
			err:        &pkgengine.Refusal{Code: pkgengine.RefusalPolicy, Policy: "require-tests", Reason: "plan must include verification"},
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "policy", wantPolicy: "require-tests",
		},
		{
			name:       "refusal approval",
			err:        &pkgengine.Refusal{Code: pkgengine.RefusalApproval, Reason: "rules changed"},
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "approval",
		},
		{
			name:       "refusal budget",
			err:        &pkgengine.Refusal{Code: pkgengine.RefusalBudget, Reason: "over cap"},
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "budget",
		},
		{
			name:       "usage error",
			err:        usageError{err: errors.New("bad flag")},
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "usage",
		},
		{
			name:       "plan changed",
			err:        fmt.Errorf("approve: %w", pkgengine.ErrPlanChanged),
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "plan_changed",
		},
		{
			name:       "not found",
			err:        fmt.Errorf("load run: %w", pkgengine.ErrNotFound),
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "not_found",
		},
		{
			name:       "operation conflict",
			err:        fmt.Errorf("start: %w", pkgengine.ErrOperationConflict),
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "operation_conflict",
		},
		{
			name:       "cursor expired",
			err:        fmt.Errorf("events: %w", pkgengine.ErrCursorExpired),
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "cursor_expired",
		},
		{
			name:       "domain invalid",
			err:        fmt.Errorf("validate: %w", domain.ErrInvalid),
			wantStatus: statusInvalid, wantExit: exitInvalid, wantCode: "invalid",
		},
		{
			name:       "context canceled",
			err:        fmt.Errorf("follow: %w", context.Canceled),
			wantStatus: statusCancelled, wantExit: exitCancelled, wantCode: "cancelled",
		},
		{
			name:       "context deadline exceeded",
			err:        fmt.Errorf("wait: %w", context.DeadlineExceeded),
			wantStatus: statusTimedOut, wantExit: exitTimedOut, wantCode: "timed_out",
		},
		{
			name:       "wait timeout error",
			err:        waitTimeoutError{err: errors.New("exceeded 5m wait limit")},
			wantStatus: statusTimedOut, wantExit: exitTimedOut, wantCode: "timed_out",
		},
		{
			name:       "data dir in use",
			err:        fmt.Errorf("open engine: %w", pkgengine.ErrDataDirInUse),
			wantStatus: statusFailed, wantExit: exitFailed, wantCode: "data_dir_in_use",
		},
		{
			name:       "engine closed",
			err:        fmt.Errorf("start: %w", pkgengine.ErrClosed),
			wantStatus: statusFailed, wantExit: exitFailed, wantCode: "closed",
		},
		{
			name:       "unexpected error",
			err:        errors.New("disk full"),
			wantStatus: statusFailed, wantExit: exitFailed, wantCode: "internal",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := workflowFromError("workflow run", test.err)
			if got.SchemaVersion != workflowSchemaVersion {
				t.Errorf("SchemaVersion = %d, want %d", got.SchemaVersion, workflowSchemaVersion)
			}
			if got.Status != test.wantStatus || got.ExitCode != test.wantExit {
				t.Errorf("got (%q, %d), want (%q, %d)", got.Status, got.ExitCode, test.wantStatus, test.wantExit)
			}
			if got.Error == nil {
				t.Fatal("expected non-nil Error")
			}
			if got.Error.Code != test.wantCode || got.Error.Policy != test.wantPolicy {
				t.Errorf("error = %+v, want code=%q policy=%q", got.Error, test.wantCode, test.wantPolicy)
			}
		})
	}
}

func TestWorkflowFromRunNeverReportsPendingApprovalAsSuccess(t *testing.T) {
	t.Parallel()
	reviewDecision := []pkgengine.Decision{{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "dec-review",
		Run:           "run-1",
		Stage:         "review",
		Round:         1,
		Kind:          event.GateReview,
		State:         pkgengine.DecisionPending,
		Question:      "Approve changes?",
	}}
	inputDecision := []pkgengine.Decision{{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "dec-input",
		Run:           "run-1",
		Stage:         "implement",
		Round:         1,
		Kind:          event.GateInput,
		State:         pkgengine.DecisionPending,
		Question:      "Which port?",
	}}

	tests := []struct {
		name         string
		state        pkgengine.RunState
		pending      []pkgengine.Decision
		wantStatus   workflowStatus
		wantExit     int
		wantAwaiting workflowAwaiting
	}{
		{"completed", pkgengine.RunCompleted, nil, statusOK, exitOK, ""},
		{"reviewing pauses", pkgengine.RunReviewing, reviewDecision, statusPaused, exitPaused, awaitingDecision},
		{"waiting on review pauses", pkgengine.RunWaiting, reviewDecision, statusPaused, exitPaused, awaitingDecision},
		{"waiting on mid-step needs input", pkgengine.RunWaiting, inputDecision, statusNeedsInput, exitNeedsInput, awaitingDecision},
		{"waiting without decisions needs input", pkgengine.RunWaiting, nil, statusNeedsInput, exitNeedsInput, awaitingDecision},
		{"cancelled", pkgengine.RunCancelled, nil, statusCancelled, exitCancelled, ""},
		{"failed", pkgengine.RunFailed, nil, statusFailed, exitFailed, ""},
		{"interrupted", pkgengine.RunInterrupted, nil, statusFailed, exitFailed, ""},
		{"queued is not ok", pkgengine.RunQueued, nil, statusFailed, exitFailed, ""},
		{"running is not ok", pkgengine.RunRunning, nil, statusFailed, exitFailed, ""},
		{"cancelling is not ok", pkgengine.RunCancelling, nil, statusFailed, exitFailed, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := workflowFromRun("workflow run", pkgengine.Run{ID: "run-1", State: test.state}, test.pending)
			if got.Status != test.wantStatus || got.ExitCode != test.wantExit || got.Awaiting != test.wantAwaiting {
				t.Fatalf("got status=%q exit=%d awaiting=%q, want status=%q exit=%d awaiting=%q",
					got.Status, got.ExitCode, got.Awaiting, test.wantStatus, test.wantExit, test.wantAwaiting)
			}
			if test.state != pkgengine.RunCompleted && got.ExitCode == exitOK {
				t.Fatalf("non-completed run state %q must never exit 0", test.state)
			}
		})
	}

	pausedPlan := workflowPausedPlan("workflow run", pkgengine.Plan{ID: "plan-1", Digest: "abc"})
	if pausedPlan.Status != statusPaused || pausedPlan.ExitCode != exitPaused || pausedPlan.Awaiting != awaitingPlanApproval {
		t.Fatalf("paused plan = %+v, want paused/4/plan_approval", pausedPlan)
	}
}

func TestParseOutputModeRejectsConflictsAndNonStreamingJSONL(t *testing.T) {
	t.Parallel()
	if mode, err := parseOutputMode(false, false, false); err != nil || mode != outputHuman {
		t.Fatalf("default mode = (%v, %v), want human", mode, err)
	}
	if mode, err := parseOutputMode(true, false, false); err != nil || mode != outputJSON {
		t.Fatalf("--json = (%v, %v), want json", mode, err)
	}
	if mode, err := parseOutputMode(false, true, true); err != nil || mode != outputJSONL {
		t.Fatalf("--jsonl on streaming command = (%v, %v), want jsonl", mode, err)
	}
	if _, err := parseOutputMode(true, true, true); err == nil {
		t.Fatal("--json and --jsonl together must fail")
	} else if got := workflowFromError("workflow run", err); got.ExitCode != exitInvalid {
		t.Fatalf("conflict exit = %d, want %d", got.ExitCode, exitInvalid)
	}
	if _, err := parseOutputMode(false, true, false); err == nil {
		t.Fatal("--jsonl on non-streaming command must fail")
	} else if got := workflowFromError("workflow plan", err); got.ExitCode != exitInvalid {
		t.Fatalf("non-streaming --jsonl exit = %d, want %d", got.ExitCode, exitInvalid)
	}
}

type failingSecretStore struct{}

func (failingSecretStore) Get(string) (string, error) { return "", errors.New("keychain locked") }
func (failingSecretStore) Set(string, string) error   { return errors.New("keychain locked") }
func (failingSecretStore) Delete(string) error        { return errors.New("keychain locked") }

func TestLoadConfiguredSecretValuesSkipsKeychainFailuresAndUsesEnvFirst(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		File: config.File{
			Secrets: []config.SecretRef{
				{Name: "ENV_SECRET"},
				{Name: "KEYCHAIN_SECRET"},
			},
		},
	}
	resolver := secrets.Resolver{
		Store: failingSecretStore{},
		Environ: func(name string) string {
			if name == "ENV_SECRET" {
				return "from-env-secret-123"
			}
			return ""
		},
	}
	values := loadConfiguredSecretValues(cfg, resolver)
	if len(values) != 1 || values[0] != "from-env-secret-123" {
		t.Fatalf("loadConfiguredSecretValues = %q, want [from-env-secret-123]", values)
	}
}

func TestWorkflowStreamsSeparateStdoutAndStderrAndRedactSecrets(t *testing.T) {
	t.Parallel()
	store := secrets.NewMemory()
	if err := store.Set("LINEAR_API_KEY", "lin_api_super_secret_value"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("SHORT_PART", "super_secret"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("ESCAPED_SECRET", `sec"ret\val<&>123`); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("TINY_VAL", "abc"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		File: config.File{
			Secrets: []config.SecretRef{
				{Name: "LINEAR_API_KEY"},
				{Name: "SHORT_PART"},
				{Name: "ESCAPED_SECRET"},
				{Name: "TINY_VAL"},
				{Name: "MISSING_SECRET"},
			},
		},
	}
	resolver := secrets.Resolver{
		Store:   store,
		Environ: func(string) string { return "" },
	}
	redactor := newOutputRedactor(loadConfiguredSecretValues(cfg, resolver))

	t.Run("json error goes only to stdout and redacts raw and JSON-escaped secrets", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSON, &stdout, &stderr, redactor)
		err := streams.fail("workflow run", errors.New(`upstream failed with lin_api_super_secret_value, sec"ret\val<&>123, abc, and Authorization: Bearer sk-live-999`))
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitError(%d), got %v", exitFailed, err)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr on --json error, got %q", stderr.String())
		}
		out := stdout.String()
		for _, leaked := range []string{"lin_api_super_secret_value", "super_secret", `sec"ret`, `sec\"ret`, "sk-live-999"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("stdout leaked secret %q:\n%s", leaked, out)
			}
		}
		// Values shorter than shortestHiddenSecret are skipped so ordinary words stay intact.
		if !strings.Contains(out, "abc") {
			t.Fatalf("values shorter than shortestHiddenSecret must not be replaced:\n%s", out)
		}
		var parsed workflowResult
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("stdout must be valid JSON: %v\n%s", err, out)
		}
		if parsed.Status != statusFailed || parsed.ExitCode != exitFailed || parsed.Error == nil {
			t.Fatalf("parsed envelope = %+v", parsed)
		}
	})

	t.Run("final encoded byte check catches both raw and JSON-escaped secrets", func(t *testing.T) {
		t.Parallel()
		rawEncoded := []byte(`{"message":"contains lin_api_super_secret_value"}`)
		if err := redactor.verifyNoEncodedSecret(rawEncoded); err == nil {
			t.Fatal("expected verifyNoEncodedSecret to fail on raw secret")
		}
		escapedEncoded := []byte(`{"message":"contains sec\"ret\\val<&>123"}`)
		if err := redactor.verifyNoEncodedSecret(escapedEncoded); err == nil {
			t.Fatal("expected verifyNoEncodedSecret to fail on JSON-escaped secret")
		}
		htmlEscapedEncoded := []byte(`{"message":"contains sec\"ret\\val\u003c\u0026\u003e123"}`)
		if err := redactor.verifyNoEncodedSecret(htmlEscapedEncoded); err == nil {
			t.Fatal("expected verifyNoEncodedSecret to fail on HTML-escaped JSON secret")
		}
	})

	t.Run("line-buffered writer holds back partial secrets across Write calls", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		writer := &redactingWriter{dst: &buf, redactor: redactor}
		if _, err := writer.Write([]byte("prefix lin_api_su")); err != nil {
			t.Fatal(err)
		}
		// The prefix matching the start of the secret must be held back.
		if strings.Contains(buf.String(), "lin_api_su") {
			t.Fatalf("partial secret prefix leaked before completion: %q", buf.String())
		}
		if _, err := writer.Write([]byte("per_secret_value tail\npartial token=abc123")); err != nil {
			t.Fatal(err)
		}
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
		got := buf.String()
		if strings.Contains(got, "lin_api_super_secret_value") || strings.Contains(got, "abc123") {
			t.Fatalf("chunked writer leaked secret: %q", got)
		}
		if !strings.Contains(got, "prefix [REDACTED] tail\n") || !strings.Contains(got, "token=[REDACTED]") {
			t.Fatalf("unexpected chunked output: %q", got)
		}
	})

	t.Run("jsonl streams events on stdout and diagnostics on stderr", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSONL, &stdout, &stderr, redactor)
		if err := streams.diagnostic("starting with key lin_api_super_secret_value"); err != nil {
			t.Fatal(err)
		}
		if err := streams.writeEvent(event.Event{
			SchemaVersion: event.SchemaVersion,
			Installation:  "inst-1",
			Run:           "run-1",
			Sequence:      1,
			Time:          "2026-12-18T21:00:00Z",
			Kind:          event.KindRunCreated,
			Project:       "proj-1",
			Task:          "task-1",
			Round:         1,
		}); err != nil {
			t.Fatal(err)
		}
		err := streams.fail("workflow run", errors.New("token=topsecret42"))
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed {
			t.Fatalf("expected exitFailed, got %v", err)
		}
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("expected 1 JSONL event on stdout, got %d:\n%s", len(lines), stdout.String())
		}
		var ev event.Event
		if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
			t.Fatalf("stdout JSONL line must parse as event.Event: %v", err)
		}
		if ev.Kind != event.KindRunCreated || ev.Sequence != 1 {
			t.Fatalf("unexpected event: %+v", ev)
		}
		errText := stderr.String()
		if strings.Contains(errText, "lin_api_super_secret_value") || strings.Contains(errText, "topsecret42") {
			t.Fatalf("stderr leaked secret:\n%s", errText)
		}
		if !strings.Contains(errText, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] in stderr, got:\n%s", errText)
		}
	})

	t.Run("json redacts credential keys inside nested plan document without breaking numbers", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSON, &stdout, &stderr, redactor)
		plan := pkgengine.Plan{
			SchemaVersion: pkgengine.SchemaVersion,
			ID:            "plan-1",
			Digest:        "deadbeef",
			Project:       "proj-1",
			Task:          "task-1",
			Title:         "Uses lin_api_super_secret_value",
			Stages:        []pkgengine.Stage{},
			Cost:          event.Usage{InputTokens: 12400, OutputTokens: 320, Turns: 1},
			Document:      json.RawMessage(`{"documentVersion":1,"nested":{"api_key":"raw-key","custom_token":"tok-99","inputTokens":500}}`),
		}
		if err := streams.writeJSONResult(workflowOK("workflow plan", plan)); err != nil {
			t.Fatal(err)
		}
		out := stdout.String()
		for _, leaked := range []string{"lin_api_super_secret_value", "raw-key", "tok-99"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("JSON leaked %q:\n%s", leaked, out)
			}
		}
		if !strings.Contains(out, `"inputTokens": 12400`) || !strings.Contains(out, `"inputTokens": 500`) {
			t.Fatalf("numeric token counts must be preserved:\n%s", out)
		}
	})

	t.Run("human stdout redacts secrets", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputHuman, &stdout, &stderr, redactor)
		if err := streams.writeHuman("done password=hunter2 key=lin_api_super_secret_value\n"); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(stdout.String(), "hunter2") || strings.Contains(stdout.String(), "lin_api_super_secret_value") {
			t.Fatalf("human stdout leaked secret: %q", stdout.String())
		}
	})
}

func TestWorkflowContractGoldenFixtures(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC)
	finished := started.Add(4*time.Minute + 12*time.Second)

	completedRun := pkgengine.Run{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "run-1",
		Plan:          "plan-1",
		Digest:        "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Project:       "proj-1",
		Task:          "task-1",
		Title:         "Add health check endpoint",
		State:         pkgengine.RunCompleted,
		Round:         1,
		Branch:        "feature/health-check",
		StartedAt:     started,
		FinishedAt:    finished,
		Cost:          event.Usage{InputTokens: 12400, CacheReadTokens: 4200, OutputTokens: 1850, Turns: 4},
		LastEvent:     "42",
	}

	pausedRun := completedRun
	pausedRun.State = pkgengine.RunReviewing
	pausedRun.FinishedAt = time.Time{}
	pausedRun.Waiting = []pkgengine.DecisionID{"dec-1"}
	pausedRun.LastEvent = ""

	reviewPending := []pkgengine.Decision{{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "dec-1",
		Run:           "run-1",
		Stage:         "review",
		Round:         1,
		Kind:          event.GateReview,
		State:         pkgengine.DecisionPending,
		AskedBy:       "rule:feature",
		Question:      "Review changes before finishing",
		Target:        "implement",
	}}

	// On needs_input, the CLI cancelled the run before stopping, so result is
	// the Run in state "cancelled" and pending holds the unanswered decision as
	// stored in state "cancelled" (ADR-017).
	needsInputRun := completedRun
	needsInputRun.State = pkgengine.RunCancelled
	needsInputRun.FinishedAt = started.Add(90 * time.Second)
	needsInputRun.LastEvent = ""
	inputUnanswered := []pkgengine.Decision{{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "dec-2",
		Run:           "run-1",
		Stage:         "implement",
		Round:         1,
		Kind:          event.GateInput,
		State:         pkgengine.DecisionCancelled,
		AskedBy:       "agent:implementer",
		Question:      "Which port should the health endpoint listen on?",
	}}

	pausedPlan := pkgengine.Plan{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "plan-1",
		Digest:        "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Project:       "proj-1",
		Task:          "task-1",
		Title:         "Add health check endpoint",
		Stages: []pkgengine.Stage{{
			ID:         "implement",
			Title:      "Implement",
			Kind:       "agent",
			Agent:      "implementer",
			Runtime:    "claude",
			Permission: "worktree",
		}},
		Cost:     event.Usage{InputTokens: 3100, OutputTokens: 420, Turns: 1},
		Document: json.RawMessage(`{"documentVersion":1}`),
	}

	cases := []struct {
		name   string
		result workflowResult
	}{
		{"completed_run.json", workflowFromRun("workflow run", completedRun, nil)},
		{"paused_review.json", workflowFromRun("workflow run", pausedRun, reviewPending)},
		{"paused_plan.json", workflowPausedPlan("workflow run", pausedPlan)},
		{"needs_input.json", workflowNeedsInput("workflow run", needsInputRun, inputUnanswered)},
		{"policy_refusal.json", workflowFromError("workflow approve", &pkgengine.Refusal{
			Code:   pkgengine.RefusalPolicy,
			Policy: "require-tests",
			Reason: "plan must include a verification stage",
		})},
	}

	redactor := newOutputRedactor(nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := redactor.redactJSON(tc.result, true)
			if err != nil {
				t.Fatal(err)
			}
			assertGolden(t, filepath.Join("testdata", "workflow_contract", tc.name), got)
		})
	}

	t.Run("events.jsonl", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSONL, &stdout, &stderr, redactor)
		events := []event.Event{
			{
				SchemaVersion: event.SchemaVersion,
				Installation:  "inst-1",
				Run:           "run-1",
				Sequence:      1,
				Time:          "2026-12-18T21:00:00Z",
				Kind:          event.KindRunCreated,
				Project:       "proj-1",
				Task:          "task-1",
				Round:         1,
			},
			{
				SchemaVersion: event.SchemaVersion,
				Installation:  "inst-1",
				Run:           "run-1",
				Sequence:      2,
				Time:          "2026-12-18T21:02:15Z",
				Kind:          event.KindRunWaiting,
				Project:       "proj-1",
				Task:          "task-1",
				Round:         1,
				Gate:          &event.Gate{Kind: event.GateReview, Stage: "review", ID: "dec-1"},
			},
		}
		for _, ev := range events {
			if err := streams.writeEvent(ev); err != nil {
				t.Fatal(err)
			}
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		assertGolden(t, filepath.Join("testdata", "workflow_contract", "events.jsonl"), stdout.Bytes())
	})
}

func assertGolden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *updateContractGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden fixture %s (run with -update-contract-golden to create): %v", path, err)
	}
	if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))) {
		t.Fatalf("output does not match golden fixture %s:\ngot:\n%s\nwant:\n%s", path, got, want)
	}
}
