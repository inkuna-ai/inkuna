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
			name:       "internal context deadline exceeded maps to failed",
			err:        fmt.Errorf("close engine: %w", context.DeadlineExceeded),
			wantStatus: statusFailed, wantExit: exitFailed, wantCode: "internal",
		},
		{
			name:       "wait timeout error maps to timed_out",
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
		wantErrCode  string
	}{
		{"completed", pkgengine.RunCompleted, nil, statusOK, exitOK, "", ""},
		{"reviewing pauses", pkgengine.RunReviewing, reviewDecision, statusPaused, exitPaused, awaitingDecision, ""},
		{"waiting on review pauses", pkgengine.RunWaiting, reviewDecision, statusPaused, exitPaused, awaitingDecision, ""},
		{"waiting on mid-step is not a final outcome", pkgengine.RunWaiting, inputDecision, statusFailed, exitFailed, "", "internal"},
		{"waiting without decisions is not a final outcome", pkgengine.RunWaiting, nil, statusFailed, exitFailed, "", "internal"},
		{"cancelled", pkgengine.RunCancelled, nil, statusCancelled, exitCancelled, "", "cancelled"},
		{"failed", pkgengine.RunFailed, nil, statusFailed, exitFailed, "", "run_failed"},
		{"interrupted", pkgengine.RunInterrupted, nil, statusFailed, exitFailed, "", "run_interrupted"},
		{"queued is not ok", pkgengine.RunQueued, nil, statusFailed, exitFailed, "", "internal"},
		{"running is not ok", pkgengine.RunRunning, nil, statusFailed, exitFailed, "", "internal"},
		{"cancelling is not ok", pkgengine.RunCancelling, nil, statusFailed, exitFailed, "", "internal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := workflowFromRun("workflow run", pkgengine.Run{ID: "run-1", State: test.state}, test.pending)
			if got.Status != test.wantStatus || got.ExitCode != test.wantExit || got.Awaiting != test.wantAwaiting {
				t.Fatalf("got status=%q exit=%d awaiting=%q, want status=%q exit=%d awaiting=%q",
					got.Status, got.ExitCode, got.Awaiting, test.wantStatus, test.wantExit, test.wantAwaiting)
			}
			if test.wantErrCode != "" && (got.Error == nil || got.Error.Code != test.wantErrCode) {
				t.Fatalf("error = %+v, want code %q", got.Error, test.wantErrCode)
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

	cancelledDecisions := []pkgengine.Decision{{
		SchemaVersion: pkgengine.SchemaVersion,
		ID:            "dec-input",
		Run:           "run-1",
		Stage:         "implement",
		Round:         1,
		Kind:          event.GateInput,
		State:         pkgengine.DecisionCancelled,
		Question:      "Which port?",
	}}
	needsInput := workflowNeedsInput("workflow run", pkgengine.Run{ID: "run-1", State: pkgengine.RunCancelled}, cancelledDecisions)
	if needsInput.Status != statusNeedsInput || needsInput.ExitCode != exitNeedsInput ||
		needsInput.Awaiting != awaitingDecision || needsInput.Error == nil || needsInput.Error.Code != "needs_input" {
		t.Fatalf("workflowNeedsInput = %+v, want needs_input/5/decision", needsInput)
	}
}

func TestWorkflowResultPendingKeyPresenceAndFieldOrder(t *testing.T) {
	t.Parallel()
	redactor := newOutputRedactor(nil)
	run := pkgengine.Run{ID: "run-1", State: pkgengine.RunReviewing}
	plan := pkgengine.Plan{ID: "plan-1", Digest: "abc"}
	decision := pkgengine.Decision{ID: "dec-1", Run: "run-1", Stage: "review", Round: 1, Kind: event.GateReview, State: pkgengine.DecisionPending}

	tests := []struct {
		name        string
		result      workflowResult
		wantPending bool
		wantEmpty   bool
	}{
		{"decision with non-empty pending includes pending", workflowPausedDecision("workflow run", run, []pkgengine.Decision{decision}), true, false},
		{"decision with nil pending includes empty pending array", workflowPausedDecision("workflow run", run, nil), true, true},
		{"decision with empty pending includes empty pending array", workflowNeedsInput("workflow run", pkgengine.Run{ID: "run-1", State: pkgengine.RunCancelled}, []pkgengine.Decision{}), true, true},
		{"plan_approval omits pending", workflowPausedPlan("workflow run", plan), false, false},
		{"ok omits pending", workflowOK("workflow plan", plan), false, false},
		{"error omits pending", workflowFromError("workflow run", errors.New("boom")), false, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := redactor.redactJSON(test.result, true)
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &raw); err != nil {
				t.Fatalf("invalid JSON: %v\n%s", err, encoded)
			}
			val, present := raw["pending"]
			if present != test.wantPending {
				t.Fatalf("pending present = %v, want %v:\n%s", present, test.wantPending, encoded)
			}
			if test.wantEmpty && string(val) != "[]" {
				t.Fatalf("empty pending = %s, want []", val)
			}
			// Envelopes must begin with schemaVersion, command, status, exitCode in that order.
			keys := topLevelJSONKeys(t, encoded)
			wantPrefix := []string{"schemaVersion", "command", "status", "exitCode"}
			if len(keys) < len(wantPrefix) {
				t.Fatalf("keys = %v, want prefix %v", keys, wantPrefix)
			}
			for i, wantKey := range wantPrefix {
				if keys[i] != wantKey {
					t.Fatalf("key %d = %q, want %q (all keys: %v)", i, keys[i], wantKey, keys)
				}
			}
		})
	}
}

func topLevelJSONKeys(t *testing.T, data []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("expected object start, got (%v, %v)", tok, err)
	}
	var keys []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, keyTok.(string))
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			t.Fatal(err)
		}
	}
	return keys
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
	if len(values) != 1 || values[0].name != "ENV_SECRET" || values[0].value != "from-env-secret-123" {
		t.Fatalf("loadConfiguredSecretValues = %+v, want [{ENV_SECRET from-env-secret-123}]", values)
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
	cfg := config.Config{
		File: config.File{
			Secrets: []config.SecretRef{
				{Name: "LINEAR_API_KEY"},
				{Name: "SHORT_PART"},
				{Name: "ESCAPED_SECRET"},
				{Name: "MISSING_SECRET"},
			},
		},
	}
	resolver := secrets.Resolver{
		Store:   store,
		Environ: func(string) string { return "" },
	}
	redactor := newOutputRedactor(loadConfiguredSecretValues(cfg, resolver))

	t.Run("json error redacts raw and JSON-escaped declared secrets", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSON, &stdout, &stderr, redactor)
		err := streams.fail("workflow run", errors.New(`upstream failed with lin_api_super_secret_value, sec"ret\val<&>123, and Authorization: Bearer sk-live-999`))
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
		var parsed workflowResult
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("stdout must be valid JSON: %v\n%s", err, out)
		}
		if parsed.Status != statusFailed || parsed.ExitCode != exitFailed || parsed.Error == nil {
			t.Fatalf("parsed envelope = %+v", parsed)
		}
	})

	t.Run("short secrets are skipped everywhere, with one warning", func(t *testing.T) {
		t.Parallel()
		shortRedactor := newOutputRedactor([]namedSecret{
			{name: "SHORT_SECRET", value: "s3cr3"},
			{name: "LONG_SECRET", value: "lin_api_super_secret_value"},
		})
		wantWarning := "inkunactl: secret SHORT_SECRET is shorter than 6 bytes and is not hidden in output\n"

		// JSON mode skips the short value, redacts the long one, and warns once on stderr naming only the secret.
		var jsonOut, jsonErr bytes.Buffer
		jsonStreams := newWorkflowStreams(outputJSON, &jsonOut, &jsonErr, shortRedactor)
		err := jsonStreams.fail("workflow run", errors.New("saw s3cr3 and lin_api_super_secret_value"))
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed {
			t.Fatalf("expected exitFailed, got %v", err)
		}
		if !strings.Contains(jsonOut.String(), "s3cr3") || strings.Contains(jsonOut.String(), "lin_api_super_secret_value") {
			t.Fatalf("unexpected JSON output:\n%s", jsonOut.String())
		}
		if jsonErr.String() != wantWarning || strings.Contains(jsonErr.String(), "s3cr3") {
			t.Fatalf("JSON stderr = %q, want %q", jsonErr.String(), wantWarning)
		}

		// JSONL mode skips the short value across multiple events and warns only once.
		var jsonlOut, jsonlErr bytes.Buffer
		jsonlStreams := newWorkflowStreams(outputJSONL, &jsonlOut, &jsonlErr, shortRedactor)
		for seq := int64(1); seq <= 2; seq++ {
			if err := jsonlStreams.writeEvent(event.Event{
				SchemaVersion: event.SchemaVersion,
				Installation:  "inst-1",
				Run:           "run-1",
				Sequence:      seq,
				Time:          "2026-12-18T21:00:00Z",
				Kind:          event.KindStageTool,
				Project:       "proj-1",
				Task:          "task-1",
				Round:         1,
				Tool:          "read-s3cr3",
			}); err != nil {
				t.Fatal(err)
			}
		}
		if !strings.Contains(jsonlOut.String(), "read-s3cr3") {
			t.Fatalf("JSONL must skip values shorter than shortestHiddenSecret:\n%s", jsonlOut.String())
		}
		if jsonlErr.String() != wantWarning {
			t.Fatalf("JSONL stderr = %q, want one warning %q", jsonlErr.String(), wantWarning)
		}

		// Human mode skips the short value, redacts the long one, and warns once.
		var humanOut, humanErr bytes.Buffer
		humanStreams := newWorkflowStreams(outputHuman, &humanOut, &humanErr, shortRedactor)
		if err := humanStreams.writeHuman("short s3cr3 stays; long lin_api_super_secret_value hides\n"); err != nil {
			t.Fatal(err)
		}
		if err := humanStreams.writeHuman("second line s3cr3\n"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(humanOut.String(), "s3cr3") || strings.Contains(humanOut.String(), "lin_api_super_secret_value") {
			t.Fatalf("unexpected human stdout: %q", humanOut.String())
		}
		if humanErr.String() != wantWarning {
			t.Fatalf("human stderr = %q, want one warning %q", humanErr.String(), wantWarning)
		}

		// A declared secret "1" does not withhold a completed Run under --json.
		oneRedactor := newOutputRedactor([]namedSecret{{name: "TINY_ONE", value: "1"}})
		var oneOut, oneErr bytes.Buffer
		oneStreams := newWorkflowStreams(outputJSON, &oneOut, &oneErr, oneRedactor)
		completedRun := pkgengine.Run{
			SchemaVersion: pkgengine.SchemaVersion,
			ID:            "run-1",
			State:         pkgengine.RunCompleted,
			Round:         1,
		}
		if err := oneStreams.writeJSONResult(workflowFromRun("workflow run", completedRun, nil)); err != nil {
			t.Fatalf("short declared secret \"1\" must not withhold completed run: %v", err)
		}
		var parsed workflowResult
		if err := json.Unmarshal(oneOut.Bytes(), &parsed); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, oneOut.String())
		}
		if parsed.Status != statusOK || parsed.ExitCode != exitOK {
			t.Fatalf("got status=%q exit=%d, want ok/0", parsed.Status, parsed.ExitCode)
		}
		wantOneWarn := "inkunactl: secret TINY_ONE is shorter than 6 bytes and is not hidden in output\n"
		if oneErr.String() != wantOneWarn {
			t.Fatalf("stderr = %q, want %q", oneErr.String(), wantOneWarn)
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

	t.Run("writeJSONResult fails closed with one fallback envelope when numeric output contains secret", func(t *testing.T) {
		t.Parallel()
		numRedactor := newOutputRedactor([]namedSecret{{name: "PIN", value: "123456"}})
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSON, &stdout, &stderr, numRedactor)
		run := pkgengine.Run{
			SchemaVersion: pkgengine.SchemaVersion,
			ID:            "run-1",
			State:         pkgengine.RunCompleted,
			Cost:          event.Usage{InputTokens: 1234567},
		}
		err := streams.writeJSONResult(workflowOK("workflow run", run))
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitError(%d), got %v", exitFailed, err)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr on fallback envelope, got %q", stderr.String())
		}
		if strings.Contains(stdout.String(), "123456") {
			t.Fatalf("fallback leaked secret:\n%s", stdout.String())
		}
		var parsed workflowResult
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("fallback must be valid JSON: %v\n%s", err, stdout.String())
		}
		if parsed.SchemaVersion != workflowSchemaVersion || parsed.Command != "workflow run" ||
			parsed.Status != statusFailed || parsed.ExitCode != exitFailed ||
			parsed.Result != nil || parsed.Pending != nil ||
			parsed.Error == nil || parsed.Error.Code != "internal" ||
			parsed.Error.Message != "output withheld: it contained a declared secret" {
			t.Fatalf("unexpected fallback envelope: %+v", parsed)
		}
	})

	t.Run("writeJSONResult fallback checks verifyNoEncodedSecret when secret equals internal or schemaVersion", func(t *testing.T) {
		t.Parallel()
		// When a declared secret equals "internal", the fallback uses an alternate
		// open-set code rather than emitting "internal" to stdout.
		internalRedactor := newOutputRedactor([]namedSecret{{name: "INTERNAL_TOK", value: "internal"}})
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSON, &stdout, &stderr, internalRedactor)
		err := streams.writeJSONResult(workflowOK("workflow run", func() {}))
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitError(%d), got %v", exitFailed, err)
		}
		if strings.Contains(stdout.String(), "internal") {
			t.Fatalf("fallback leaked declared secret \"internal\":\n%s", stdout.String())
		}
		var parsed workflowResult
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("fallback must be valid JSON: %v\n%s", err, stdout.String())
		}
		if parsed.SchemaVersion != workflowSchemaVersion || parsed.Status != statusFailed || parsed.ExitCode != exitFailed ||
			parsed.Error == nil || parsed.Error.Code != "output_withheld" {
			t.Fatalf("unexpected alternate fallback envelope: %+v", parsed)
		}

		// When a declared secret collides with a required schema keyword like
		// "schemaVersion", stdout is withheld completely rather than leaking it.
		schemaRedactor := newOutputRedactor([]namedSecret{{name: "SCHEMA_KEY", value: "schemaVersion"}})
		var stdout2, stderr2 bytes.Buffer
		streams2 := newWorkflowStreams(outputJSON, &stdout2, &stderr2, schemaRedactor)
		err = streams2.writeJSONResult(workflowOK("workflow run", map[string]any{"ok": true}))
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitError(%d), got %v", exitFailed, err)
		}
		if stdout2.Len() != 0 {
			t.Fatalf("expected empty stdout when fallback collides with schema keyword, got:\n%s", stdout2.String())
		}
		if strings.Contains(stderr2.String(), "schemaVersion") || !strings.Contains(stderr2.String(), "output withheld") {
			t.Fatalf("unexpected stderr: %q", stderr2.String())
		}
	})

	t.Run("secret in JSON key triggers final guard without mutating keys", func(t *testing.T) {
		t.Parallel()
		// A secret used as a map key in Plan.Document triggers the final check and fails closed.
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSON, &stdout, &stderr, redactor)
		plan := pkgengine.Plan{
			SchemaVersion: pkgengine.SchemaVersion,
			ID:            "plan-1",
			Digest:        "deadbeef",
			Project:       "proj-1",
			Task:          "task-1",
			Title:         "Clean title",
			Stages:        []pkgengine.Stage{},
			Cost:          event.Usage{InputTokens: 12400, OutputTokens: 320, Turns: 1},
			Document:      json.RawMessage(`{"documentVersion":1,"lin_api_super_secret_value":"ok"}`),
		}
		err := streams.writeJSONResult(workflowOK("workflow plan", plan))
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitError(%d), got %v", exitFailed, err)
		}
		if strings.Contains(stdout.String(), "lin_api_super_secret_value") {
			t.Fatalf("stdout leaked map key secret:\n%s", stdout.String())
		}
		var parsed workflowResult
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("fallback must be valid JSON: %v\n%s", err, stdout.String())
		}
		if parsed.Status != statusFailed || parsed.ExitCode != exitFailed || parsed.Error == nil || parsed.Error.Code != "internal" {
			t.Fatalf("unexpected fallback: %+v", parsed)
		}

		// A declared secret equal to "command" never rewrites the required "command" envelope key.
		cmdRedactor := newOutputRedactor([]namedSecret{{name: "CMD_SECRET", value: "command"}})
		var cmdOut, cmdErr bytes.Buffer
		cmdStreams := newWorkflowStreams(outputJSON, &cmdOut, &cmdErr, cmdRedactor)
		err = cmdStreams.writeJSONResult(workflowOK("workflow validate", workflowValidateResult{Valid: true, Steps: 1}))
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed {
			t.Fatalf("expected exitFailed when secret collides with envelope key, got %v", err)
		}
		if strings.Contains(cmdOut.String(), `"[REDACTED]": "workflow validate"`) || strings.Contains(cmdOut.String(), "command") {
			t.Fatalf("envelope key must neither be mutated nor leaked:\n%s", cmdOut.String())
		}

		// A declared secret equal to "invalid" never mutates status to "[REDACTED]"
		// with exitCode 2; preserving closed-set envelope metadata lets the final
		// check trigger the fail-closed fallback envelope with exitCode 1.
		invRedactor := newOutputRedactor([]namedSecret{{name: "INV_SECRET", value: "invalid"}})
		var invOut, invErr bytes.Buffer
		invStreams := newWorkflowStreams(outputJSON, &invOut, &invErr, invRedactor)
		err = invStreams.fail("workflow validate", usageError{err: errors.New("bad input")})
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitFailed when secret equals status \"invalid\", got %v", err)
		}
		if invErr.Len() != 0 {
			t.Fatalf("expected empty stderr on fallback envelope, got %q", invErr.String())
		}
		if strings.Contains(invOut.String(), "invalid") || strings.Contains(invOut.String(), `"status": "[REDACTED]"`) {
			t.Fatalf("status must not be mutated to [REDACTED] or leak \"invalid\":\n%s", invOut.String())
		}
		var invParsed workflowResult
		if err := json.Unmarshal(invOut.Bytes(), &invParsed); err != nil {
			t.Fatalf("fallback must be valid JSON: %v\n%s", err, invOut.String())
		}
		if invParsed.Status != statusFailed || invParsed.ExitCode != exitFailed || invParsed.Error == nil || invParsed.Error.Code != "internal" {
			t.Fatalf("unexpected fallback for secret \"invalid\": %+v", invParsed)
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

	t.Run("writeEvent fails closed with empty stdout and diagnostic on stderr", func(t *testing.T) {
		t.Parallel()
		numRedactor := newOutputRedactor([]namedSecret{{name: "PIN", value: "123456"}})
		var stdout, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSONL, &stdout, &stderr, numRedactor)
		err := streams.writeEvent(event.Event{
			SchemaVersion: event.SchemaVersion,
			Installation:  "inst-1",
			Run:           "run-1",
			Sequence:      1234567,
			Time:          "2026-12-18T21:00:00Z",
			Kind:          event.KindRunCreated,
			Project:       "proj-1",
			Task:          "task-1",
			Round:         1,
		})
		var exitErr exitError
		if !errors.As(err, &exitErr) || exitErr.code != exitFailed || exitErr.Error() != "" {
			t.Fatalf("expected silent exitError(%d), got %v", exitFailed, err)
		}
		if stdout.Len() != 0 {
			t.Fatalf("withheld event must write nothing to stdout, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "event withheld") || strings.Contains(stderr.String(), "123456") {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
	})

	t.Run("jsonl matches inkunactl run events byte for byte", func(t *testing.T) {
		t.Parallel()
		ev := event.Event{
			SchemaVersion: event.SchemaVersion,
			Installation:  "inst-1",
			Run:           "run-1",
			Sequence:      7,
			Time:          "2026-12-18T21:02:15Z",
			Kind:          event.KindStageTool,
			Project:       "proj-1",
			Task:          "task-1",
			Round:         1,
			Stage:         "implement",
			Attempt:       "att-1",
			AttemptNumber: 1,
			Runtime:       "claude",
			Tool:          "Read",
			Refs:          &event.Refs{Paths: []string{"a&b.go"}},
		}
		var want bytes.Buffer
		if err := json.NewEncoder(&want).Encode(ev); err != nil {
			t.Fatal(err)
		}
		var got, stderr bytes.Buffer
		streams := newWorkflowStreams(outputJSONL, &got, &stderr, newOutputRedactor(nil))
		if err := streams.writeEvent(ev); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Bytes(), want.Bytes()) {
			t.Fatalf("jsonl mismatch:\ngot:  %s\nwant: %s", got.String(), want.String())
		}
	})

	t.Run("line-buffered writer holds back partial secrets across Write calls", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		writer := &redactingWriter{dst: &buf, redactor: redactor}
		if _, err := writer.Write([]byte("prefix lin_api_su")); err != nil {
			t.Fatal(err)
		}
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

	t.Run("line-buffered writer redacts credential value across ordinary newline", func(t *testing.T) {
		t.Parallel()
		for _, split := range []bool{false, true} {
			var buf bytes.Buffer
			writer := &redactingWriter{dst: &buf, redactor: redactor}
			if split {
				if _, err := writer.Write([]byte("password=\n")); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write([]byte("hunter2\nnext line ok\n")); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := writer.Write([]byte("password=\nhunter2\nnext line ok\n")); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Flush(); err != nil {
				t.Fatal(err)
			}
			got := buf.String()
			if strings.Contains(got, "hunter2") {
				t.Fatalf("split=%v leaked newline-separated credential: %q", split, got)
			}
			want := "password=\n[REDACTED]\nnext line ok\n"
			if got != want {
				t.Fatalf("split=%v got %q, want %q", split, got, want)
			}
		}

		// A blank line after password= ends the credential context without hiding the next line.
		var buf bytes.Buffer
		writer := &redactingWriter{dst: &buf, redactor: redactor}
		if _, err := writer.Write([]byte("password=\n\nhello\n")); err != nil {
			t.Fatal(err)
		}
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
		if buf.String() != "password=\n\nhello\n" {
			t.Fatalf("blank line after key got %q, want %q", buf.String(), "password=\n\nhello\n")
		}
	})

	t.Run("line-buffered writer preserves credential context across forced drains of oversized lines", func(t *testing.T) {
		t.Parallel()
		pad := strings.Repeat("x", longestPendingOutputLine+16)
		cases := []struct {
			name   string
			first  string
			second string
			leaked []string
			want   string
		}{
			{
				name:   "split right after equals",
				first:  pad + " password=",
				second: "hunter2\n",
				leaked: []string{"hunter2"},
				want:   "password=[REDACTED]\n",
			},
			{
				name:   "split mid-value",
				first:  pad + " password=hun",
				second: "ter2, ok\n",
				leaked: []string{"hun", "ter2"},
				want:   "password=[REDACTED], ok\n",
			},
			{
				name:   "split mid-key",
				first:  pad + " pass",
				second: "word=hunter2\n",
				leaked: []string{"hunter2"},
				want:   "password=[REDACTED]\n",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var buf bytes.Buffer
				writer := &redactingWriter{dst: &buf, redactor: redactor}
				if _, err := writer.Write([]byte(tc.first)); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write([]byte(tc.second)); err != nil {
					t.Fatal(err)
				}
				if err := writer.Flush(); err != nil {
					t.Fatal(err)
				}
				got := buf.String()
				for _, leaked := range tc.leaked {
					if strings.Contains(got, leaked) {
						t.Fatalf("forced drain leaked %q in tail %q", leaked, got[len(got)-min(len(got), 80):])
					}
				}
				if !strings.HasSuffix(got, tc.want) {
					t.Fatalf("tail = %q, want suffix %q", got[len(got)-min(len(got), 80):], tc.want)
				}
			})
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
		t.Fatalf("output does not match golden fixture %s. Scripts read this output: if the change is meant, see Compatibility in docs/cli.md for whether it raises schemaVersion, then record it with -update-contract-golden.\ngot:\n%s\nwant:\n%s", path, got, want)
	}
}
