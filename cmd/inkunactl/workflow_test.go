package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func writeWorkflowSpecFile(t *testing.T, dir, name string, spec domain.WorkflowSpec) string {
	t.Helper()
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func validTestWorkflowSpec() domain.WorkflowSpec {
	return domain.WorkflowSpec{
		Version:        1,
		ID:             "wf-1",
		TaskID:         "task-1",
		DefaultRuntime: domain.RuntimeClaude,
		MaxConcurrency: 1,
		CreatedAt:      time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC),
		Steps: []domain.WorkflowStep{{
			ID:           "implement",
			Title:        "Implement",
			Kind:         domain.StepAgent,
			Agent:        "implementer",
			Permission:   domain.PermissionWorktree,
			AllowedPaths: []string{"."},
			Budget:       domain.Budget{WallTimeSeconds: 60},
		}},
	}
}

func staticRedactor(declared ...namedSecret) redactorProvider {
	redactor := newOutputRedactor(declared)
	return func() *outputRedactor { return redactor }
}

func TestWorkflowValidateLegacyAndJSONContract(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	validPath := writeWorkflowSpecFile(t, dir, "valid.json", validTestWorkflowSpec())
	badSpec := validTestWorkflowSpec()
	badSpec.MaxConcurrency = 0
	invalidPath := writeWorkflowSpecFile(t, dir, "invalid.json", badSpec)
	malformedPath := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformedPath, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("legacy plain validate preserves output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		if err := runWorkflow([]string{"validate", validPath}, nil, &stdout, &stderr, staticRedactor()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got %q", stderr.String())
		}
		var result workflowValidateResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("invalid stdout JSON: %v\n%s", err, stdout.String())
		}
		if !result.Valid || result.Steps != 1 {
			t.Fatalf("unexpected legacy result: %+v", result)
		}
	})

	t.Run("json validate emits versioned envelope on success", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		if err := runWorkflow([]string{"validate", "--json", "--non-interactive", validPath}, nil, &stdout, &stderr, staticRedactor()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr, got %q", stderr.String())
		}
		var envelope struct {
			SchemaVersion int                    `json:"schemaVersion"`
			Command       string                 `json:"command"`
			Status        workflowStatus         `json:"status"`
			ExitCode      int                    `json:"exitCode"`
			Result        workflowValidateResult `json:"result"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
			t.Fatalf("invalid envelope JSON: %v\n%s", err, stdout.String())
		}
		if envelope.SchemaVersion != workflowSchemaVersion || envelope.Command != "workflow validate" ||
			envelope.Status != statusOK || envelope.ExitCode != exitOK ||
			!envelope.Result.Valid || envelope.Result.Steps != 1 {
			t.Fatalf("unexpected envelope: %+v", envelope)
		}
	})

	t.Run("json validate reports invalid workflow with exitInvalid and empty stderr", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		err := runWorkflow([]string{"validate", "--json", invalidPath}, nil, &stdout, &stderr, staticRedactor())
		var failure exitError
		if !errors.As(err, &failure) || failure.code != exitInvalid {
			t.Fatalf("expected exitInvalid (%d), got %v", exitInvalid, err)
		}
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr in --json mode, got %q", stderr.String())
		}
		var envelope workflowResult
		if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
			t.Fatalf("invalid envelope JSON: %v\n%s", err, stdout.String())
		}
		if envelope.Status != statusInvalid || envelope.ExitCode != exitInvalid || envelope.Error == nil || envelope.Error.Code != "invalid" {
			t.Fatalf("unexpected invalid envelope: %+v", envelope)
		}
	})

	t.Run("default validate reports malformed JSON on stderr with empty stdout and exitInvalid", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		err := runWorkflow([]string{"validate", malformedPath}, nil, &stdout, &stderr, staticRedactor())
		var failure exitError
		if !errors.As(err, &failure) || failure.code != exitInvalid {
			t.Fatalf("expected exitInvalid (%d), got %v", exitInvalid, err)
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout on failure, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "parse workflow") {
			t.Fatalf("expected diagnostic on stderr, got %q", stderr.String())
		}
	})

	t.Run("static usage errors skip redactor loader", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		loader := func() *outputRedactor {
			calls.Add(1)
			return newOutputRedactor(nil)
		}
		for _, args := range [][]string{nil, {"validate"}, {"validate", "--jsonl", validPath}, {"validate", "--json", "--jsonl", validPath}} {
			var stdout, stderr bytes.Buffer
			err := runWorkflow(args, nil, &stdout, &stderr, loader)
			var failure exitError
			if !errors.As(err, &failure) || failure.code != exitInvalid {
				t.Fatalf("args %v: expected exitInvalid (%d), got %v", args, exitInvalid, err)
			}
			if stdout.Len() != 0 {
				t.Fatalf("args %v: expected empty stdout, got %q", args, stdout.String())
			}
		}
		if calls.Load() != 0 {
			t.Fatalf("redactor loader called %d times on static usage errors, want 0", calls.Load())
		}
	})

	t.Run("argument-echoing usage errors redact declared secrets", func(t *testing.T) {
		t.Parallel()
		for _, secretVal := range []string{"declared-secret-value", `abc"def`} {
			provider := staticRedactor(namedSecret{name: "API_TOKEN", value: secretVal})
			for _, args := range [][]string{{secretVal}, {"validate", "--" + secretVal}, {"validate", "--json", "--" + secretVal}} {
				var stdout, stderr bytes.Buffer
				err := runWorkflow(args, nil, &stdout, &stderr, provider)
				var failure exitError
				if !errors.As(err, &failure) || failure.code != exitInvalid {
					t.Fatalf("args %v: expected exitInvalid (%d), got %v", args, exitInvalid, err)
				}
				escaped := goQuotedInner(secretVal)
				for _, leaked := range []string{secretVal, escaped} {
					if strings.Contains(stdout.String(), leaked) || strings.Contains(stderr.String(), leaked) {
						t.Fatalf("args %v leaked declared secret %q:\nstdout=%s\nstderr=%s", args, leaked, stdout.String(), stderr.String())
					}
				}
			}
		}
	})

	t.Run("credential in error message is redacted", func(t *testing.T) {
		t.Parallel()
		secretFile := filepath.Join(dir, "token=supersecret999.json")
		var stdout, stderr bytes.Buffer
		err := runWorkflowValidate([]string{"--json", secretFile}, nil, &stdout, &stderr, staticRedactor(namedSecret{name: "API_TOKEN", value: "supersecret999"}))
		var failure exitError
		if !errors.As(err, &failure) || failure.code != exitFailed {
			t.Fatalf("expected exitFailed (%d), got %v", exitFailed, err)
		}
		if strings.Contains(stdout.String(), "supersecret999") || strings.Contains(stderr.String(), "supersecret999") {
			t.Fatalf("output leaked secret:\nstdout=%s\nstderr=%s", stdout.String(), stderr.String())
		}
	})
}
