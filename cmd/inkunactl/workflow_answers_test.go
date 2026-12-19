package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

func TestIsNonInteractiveAndCheckpointGates(t *testing.T) {
	t.Parallel()
	if !isNonInteractive(true, nil) {
		t.Fatal("--non-interactive flag must force noninteractive mode")
	}
	if !isNonInteractive(false, bytes.NewReader(nil)) {
		t.Fatal("non-file stdin must be noninteractive")
	}
	if !isNonInteractive(false, nil) {
		t.Fatal("nil stdin must be noninteractive")
	}
	if !isCheckpointGate(event.GateReview) {
		t.Fatal("review gate must be a checkpoint")
	}
	for _, kind := range []event.GateKind{event.GateInput, event.GatePermission, event.GateSignIn, event.GateCheck} {
		if isCheckpointGate(kind) {
			t.Errorf("mid-step gate %q must not be a checkpoint", kind)
		}
	}
}

func TestParseAnswerBookAcceptsValidYAMLAndJSON(t *testing.T) {
	t.Parallel()
	yamlDoc := `version: 1
answers:
  - stage: implement
    kind: input
    round: 1
    question: "Which port?"
    text: "8080"
  - stage: implement
    kind: input
    round: 2
    question: "Which port?"
    text: "9090"
  - stage: implement
    kind: permission
    asks:
      - "go test ./..."
      - "git status"
    allow: true
  - stage: implement
    kind: permission
    asks:
      - "git diff"
    allow: false
  - stage: implement
    kind: sign-in
    allow: false
  - stage: verify
    kind: check
    text: "retry"
`
	book, err := parseAnswerBook([]byte(yamlDoc))
	if err != nil {
		t.Fatalf("valid YAML answers rejected: %v", err)
	}
	if book.remaining() != 6 {
		t.Fatalf("remaining = %d, want 6", book.remaining())
	}

	jsonDoc := `{"version":1,"answers":[]}`
	emptyBook, err := parseAnswerBook([]byte(jsonDoc))
	if err != nil {
		t.Fatalf("valid empty JSON answers rejected: %v", err)
	}
	if emptyBook.remaining() != 0 {
		t.Fatalf("remaining = %d, want 0", emptyBook.remaining())
	}
}

func TestParseAnswerBookStrictlyRejectsInvalidAndAmbiguousInputs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		wantSub string
	}{
		{"empty", "   ", "empty"},
		{"multi document", "version: 1\nanswers: []\n---\nversion: 1\nanswers: []\n", "single document"},
		{"wrong version", "version: 2\nanswers: []\n", "unsupported answers version"},
		{"missing answers list", "version: 1\n", "answers list"},
		{"blanket autoApprove key rejected", "version: 1\nautoApprove: true\nanswers: []\n", "not found"},
		{"blanket approveAll key rejected", "version: 1\napproveAll: true\nanswers: []\n", "not found"},
		{"unknown entry key rejected", "version: 1\nanswers:\n  - stage: s\n    kind: input\n    text: ok\n    yes: true\n", "not found"},
		{"review field rejected as unknown key", "version: 1\nanswers:\n  - stage: r\n    kind: input\n    review:\n      approve: true\n", "not found"},
		{"review kind forbidden", "version: 1\nanswers:\n  - stage: r\n    kind: review\n", "review gates cannot be pre-approved"},
		{"missing stage", "version: 1\nanswers:\n  - kind: input\n    text: ok\n", "stage is required"},
		{"wildcard stage star", "version: 1\nanswers:\n  - stage: \"*\"\n    kind: input\n    text: ok\n", "wildcard"},
		{"wildcard stage glob", "version: 1\nanswers:\n  - stage: \"impl*\"\n    kind: input\n    text: ok\n", "wildcard"},
		{"wildcard stage question mark", "version: 1\nanswers:\n  - stage: \"s?\"\n    kind: input\n    text: ok\n", "wildcard"},
		{"unknown kind", "version: 1\nanswers:\n  - stage: s\n    kind: blanket\n    text: ok\n", "unknown gate kind"},
		{"negative round", "version: 1\nanswers:\n  - stage: s\n    kind: input\n    round: -1\n    text: ok\n", "round must be >= 0"},
		{"input missing text", "version: 1\nanswers:\n  - stage: s\n    kind: input\n", "text is required"},
		{"input with allow", "version: 1\nanswers:\n  - stage: s\n    kind: input\n    text: ok\n    allow: true\n", "allow is not allowed"},
		{"permission missing asks", "version: 1\nanswers:\n  - stage: s\n    kind: permission\n    allow: true\n", "exact asks"},
		{"permission wildcard ask", "version: 1\nanswers:\n  - stage: s\n    kind: permission\n    asks: [\"*\"]\n    allow: true\n", "wildcard"},
		{"permission double star ask", "version: 1\nanswers:\n  - stage: s\n    kind: permission\n    asks: [\"**\"]\n    allow: true\n", "wildcard"},
		{"permission duplicate ask", "version: 1\nanswers:\n  - stage: s\n    kind: permission\n    asks: [\"go test\", \"go test\"]\n    allow: true\n", "duplicate"},
		{"permission missing allow", "version: 1\nanswers:\n  - stage: s\n    kind: permission\n    asks: [\"go test\"]\n", "allow is required"},
		{"sign-in with asks", "version: 1\nanswers:\n  - stage: s\n    kind: sign-in\n    asks: [\"x\"]\n    allow: false\n", "asks is only allowed"},
		{"sign-in missing allow", "version: 1\nanswers:\n  - stage: s\n    kind: sign-in\n", "allow is required"},
		{"sign-in allow true refused", "version: 1\nanswers:\n  - stage: s\n    kind: sign-in\n    allow: true\n", "only accepts allow: false"},
		{
			name: "duplicate identical entries rejected at decode time",
			input: `version: 1
answers:
  - stage: implement
    kind: input
    text: "first"
  - stage: implement
    kind: input
    text: "second"
`,
			wantSub: "could match the same decision",
		},
		{
			name: "any-round entry overlapping specific round rejected at decode time",
			input: `version: 1
answers:
  - stage: implement
    kind: input
    text: "any"
  - stage: implement
    kind: input
    round: 1
    text: "r1"
`,
			wantSub: "could match the same decision",
		},
		{
			name: "empty question overlapping specific question rejected at decode time",
			input: `version: 1
answers:
  - stage: implement
    kind: input
    round: 1
    text: "any"
  - stage: implement
    kind: input
    round: 1
    question: "Which port?"
    text: "8080"
`,
			wantSub: "could match the same decision",
		},
		{
			name: "permission entries with same asks set in different order rejected at decode time",
			input: `version: 1
answers:
  - stage: implement
    kind: permission
    asks: ["go test", "git status"]
    allow: true
  - stage: implement
    kind: permission
    asks: ["git status", "go test"]
    allow: false
`,
			wantSub: "could match the same decision",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseAnswerBook([]byte(test.input))
			if err == nil {
				t.Fatalf("expected error containing %q", test.wantSub)
			}
			var usage usageError
			if !errors.As(err, &usage) {
				t.Fatalf("expected usageError (exitInvalid), got %T: %v", err, err)
			}
			if !strings.Contains(err.Error(), test.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), test.wantSub)
			}
		})
	}
}

func TestAnswerBookMatchingSingleUseExactAsksAndSignInSkip(t *testing.T) {
	t.Parallel()
	doc := `version: 1
answers:
  - stage: implement
    kind: input
    round: 1
    question: "Which port?"
    text: "8080"
  - stage: implement
    kind: input
    round: 2
    question: "Which port?"
    text: "9090"
  - stage: implement
    kind: permission
    asks:
      - "git status"
      - "go test ./..."
    allow: true
  - stage: implement
    kind: sign-in
    allow: false
  - stage: verify
    kind: check
    text: "retry"
`
	book, err := parseAnswerBook([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	// Wrong question does not match.
	if _, matched, err := book.match(pkgengine.Decision{
		ID: "dec-0", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GateInput, Question: "Other?",
	}, "op-0"); err != nil || matched {
		t.Fatalf("wrong question must not match: matched=%v err=%v", matched, err)
	}

	// Exact input match for round 1 succeeds and is single-use.
	req, matched, err := book.match(pkgengine.Decision{
		ID: "dec-1", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GateInput, Question: "Which port?",
	}, "op-1")
	if err != nil || !matched {
		t.Fatalf("expected input match: matched=%v err=%v", matched, err)
	}
	if req.Decision != "dec-1" || req.Run != "run-1" || req.Stage != "implement" || req.Round != 1 || req.Text != "8080" || req.OperationID != "op-1" {
		t.Fatalf("unexpected DecideRequest: %+v", req)
	}
	if _, matched, err := book.match(pkgengine.Decision{
		ID: "dec-1b", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GateInput, Question: "Which port?",
	}, "op-1b"); err != nil || matched {
		t.Fatalf("consumed entry must not match twice: matched=%v err=%v", matched, err)
	}

	// Distinct round 2 entry matches round 2.
	req2, matched, err := book.match(pkgengine.Decision{
		ID: "dec-r2", Run: "run-1", Stage: "implement", Round: 2, Kind: event.GateInput, Question: "Which port?",
	}, "op-r2")
	if err != nil || !matched || req2.Text != "9090" {
		t.Fatalf("expected round 2 match: req=%+v matched=%v err=%v", req2, matched, err)
	}

	// Permission asks require exact set equality (order-independent, decision asks not trimmed).
	if _, matched, err := book.match(pkgengine.Decision{
		ID: "dec-perm-untrimmed", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GatePermission,
		Asks: []string{" go test ./...", "git status"},
	}, "op-pu"); err != nil || matched {
		t.Fatalf("decision asks with leading space must not match verbatim ask: matched=%v err=%v", matched, err)
	}
	if _, matched, err := book.match(pkgengine.Decision{
		ID: "dec-perm-extra", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GatePermission,
		Asks: []string{"go test ./...", "git status", "rm -rf /"},
	}, "op-pe"); err != nil || matched {
		t.Fatalf("extra ask must never match: matched=%v err=%v", matched, err)
	}
	permReq, matched, err := book.match(pkgengine.Decision{
		ID: "dec-perm", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GatePermission,
		Asks: []string{"go test ./...", "git status"},
	}, "op-2")
	if err != nil || !matched || permReq.Allow == nil || !*permReq.Allow {
		t.Fatalf("exact order-independent permission asks must match: req=%+v matched=%v err=%v", permReq, matched, err)
	}

	// Sign-in skip (allow: false) matches cleanly.
	signInReq, matched, err := book.match(pkgengine.Decision{
		ID: "dec-sign-in", Run: "run-1", Stage: "implement", Round: 1, Kind: event.GateSignIn,
	}, "op-si")
	if err != nil || !matched || signInReq.Allow == nil || *signInReq.Allow {
		t.Fatalf("expected sign-in skip match: req=%+v matched=%v err=%v", signInReq, matched, err)
	}

	// Review gates never match an answerBook.
	if _, matched, err := book.match(pkgengine.Decision{
		ID: "dec-rev", Run: "run-1", Stage: "review", Round: 1, Kind: event.GateReview,
	}, "op-rev"); err != nil || matched {
		t.Fatalf("review gate must never match answerBook: matched=%v err=%v", matched, err)
	}

	// Check option validation rejects an answer not in Decision.Options.
	if _, _, err := book.match(pkgengine.Decision{
		ID: "dec-check-bad", Run: "run-1", Stage: "verify", Round: 1, Kind: event.GateCheck,
		Options: []string{"abort", "skip"},
	}, "op-3"); err == nil {
		t.Fatal("check answer outside Decision.Options must fail")
	} else {
		var usage usageError
		if !errors.As(err, &usage) {
			t.Fatalf("expected usageError, got %T: %v", err, err)
		}
	}
	// Because the bad-option check failed, the entry stays unused and matches a valid option.
	checkReq, matched, err := book.match(pkgengine.Decision{
		ID: "dec-check", Run: "run-1", Stage: "verify", Round: 1, Kind: event.GateCheck,
		Options: []string{"retry", "abort"},
	}, "op-4")
	if err != nil || !matched || checkReq.Text != "retry" {
		t.Fatalf("expected check match: req=%+v matched=%v err=%v", checkReq, matched, err)
	}

	// An ask containing literal glob characters like `find . -name '*.go'`
	// decodes cleanly and matches only that exact command string.
	literalGlobBook, err := parseAnswerBook([]byte("version: 1\nanswers:\n  - stage: inspect\n    kind: permission\n    asks:\n      - \"find . -name '*.go'\"\n    allow: true\n"))
	if err != nil {
		t.Fatalf("literal glob command ask must decode: %v", err)
	}
	if _, matched, err := literalGlobBook.match(pkgengine.Decision{
		ID: "dec-find-other", Run: "run-1", Stage: "inspect", Round: 1, Kind: event.GatePermission,
		Asks: []string{"find . -name '*.txt'"},
	}, "op-find-other"); err != nil || matched {
		t.Fatalf("different find command must not match: matched=%v err=%v", matched, err)
	}
	findReq, matched, err := literalGlobBook.match(pkgengine.Decision{
		ID: "dec-find", Run: "run-1", Stage: "inspect", Round: 1, Kind: event.GatePermission,
		Asks: []string{"find . -name '*.go'"},
	}, "op-find")
	if err != nil || !matched || findReq.Allow == nil || !*findReq.Allow {
		t.Fatalf("exact `find . -name '*.go'` ask must match: req=%+v matched=%v err=%v", findReq, matched, err)
	}

	if book.remaining() != 0 {
		t.Fatalf("remaining = %d, want 0", book.remaining())
	}
}

func TestLoadAnswerBookReadsFileAndRejectsOverlapOrMissingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ambiguous := `version: 1
answers:
  - stage: implement
    kind: input
    text: "first"
  - stage: implement
    kind: input
    text: "second"
`
	path := filepath.Join(dir, "answers.yaml")
	if err := os.WriteFile(path, []byte(ambiguous), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAnswerBook(path); err == nil {
		t.Fatal("ambiguous answers file must fail at decode time")
	} else {
		var usage usageError
		if !errors.As(err, &usage) {
			t.Fatalf("expected usageError, got %T: %v", err, err)
		}
	}

	if _, err := loadAnswerBook(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing answers file must fail")
	} else {
		var usage usageError
		if !errors.As(err, &usage) {
			t.Fatalf("expected usageError for missing file, got %T: %v", err, err)
		}
	}
}
