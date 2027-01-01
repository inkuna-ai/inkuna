package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// workflowSchemaVersion is the schemaVersion of every --json result envelope
// emitted by inkunactl workflow (docs/adr/017-cli-output-exit-codes-noninteractive.md).
const workflowSchemaVersion = 1

// Cross-platform process exit codes for inkunactl workflow (ADR-017).
// Commands asked to start or advance a run never map a pending approval or
// review gate to exitOK.
const (
	exitOK         = 0
	exitFailed     = 1
	exitInvalid    = 2
	exitCancelled  = 3
	exitPaused     = 4
	exitNeedsInput = 5
	exitTimedOut   = 6
)

// workflowStatus is the closed-set outcome reported by --json envelopes.
type workflowStatus string

const (
	statusOK         workflowStatus = "ok"
	statusFailed     workflowStatus = "failed"
	statusInvalid    workflowStatus = "invalid"
	statusCancelled  workflowStatus = "cancelled"
	statusPaused     workflowStatus = "paused"
	statusNeedsInput workflowStatus = "needs_input"
	statusTimedOut   workflowStatus = "timed_out"
)

// workflowStatuses lists every closed-set workflowStatus defined by schemaVersion 1.
func workflowStatuses() []workflowStatus {
	return []workflowStatus{
		statusOK,
		statusFailed,
		statusInvalid,
		statusCancelled,
		statusPaused,
		statusNeedsInput,
		statusTimedOut,
	}
}

// exitCode maps a workflowStatus one-to-one to its process exit code.
func (status workflowStatus) exitCode() int {
	switch status {
	case statusOK:
		return exitOK
	case statusFailed:
		return exitFailed
	case statusInvalid:
		return exitInvalid
	case statusCancelled:
		return exitCancelled
	case statusPaused:
		return exitPaused
	case statusNeedsInput:
		return exitNeedsInput
	case statusTimedOut:
		return exitTimedOut
	default:
		return exitFailed
	}
}

// workflowAwaiting is the closed-set checkpoint reason present when a command
// pauses or stops for input.
type workflowAwaiting string

const (
	awaitingPlanApproval workflowAwaiting = "plan_approval"
	awaitingDecision     workflowAwaiting = "decision"
)

// workflowResult is the single versioned JSON document written to stdout under
// --json for every inkunactl workflow outcome, including pauses and failures.
// When Awaiting is awaitingDecision, MarshalJSON always emits the "pending"
// key (as [] if nil or empty); otherwise "pending" is omitted (ADR-017).
type workflowResult struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Command       string               `json:"command"`
	Status        workflowStatus       `json:"status"`
	ExitCode      int                  `json:"exitCode"`
	Awaiting      workflowAwaiting     `json:"awaiting,omitempty"`
	Result        any                  `json:"result,omitempty"`
	Pending       []pkgengine.Decision `json:"pending,omitempty"`
	Error         *workflowError       `json:"error,omitempty"`
}

// MarshalJSON preserves field order and ensures "pending" is present whenever
// Awaiting is awaitingDecision (even when empty) and omitted otherwise.
func (result workflowResult) MarshalJSON() ([]byte, error) {
	if result.Awaiting == awaitingDecision {
		pending := result.Pending
		if pending == nil {
			pending = []pkgengine.Decision{}
		}
		type decisionEnvelope struct {
			SchemaVersion int                  `json:"schemaVersion"`
			Command       string               `json:"command"`
			Status        workflowStatus       `json:"status"`
			ExitCode      int                  `json:"exitCode"`
			Awaiting      workflowAwaiting     `json:"awaiting"`
			Result        any                  `json:"result,omitempty"`
			Pending       []pkgengine.Decision `json:"pending"`
			Error         *workflowError       `json:"error,omitempty"`
		}
		return json.Marshal(decisionEnvelope{
			SchemaVersion: result.SchemaVersion,
			Command:       result.Command,
			Status:        result.Status,
			ExitCode:      result.ExitCode,
			Awaiting:      result.Awaiting,
			Result:        result.Result,
			Pending:       pending,
			Error:         result.Error,
		})
	}
	type plainEnvelope struct {
		SchemaVersion int              `json:"schemaVersion"`
		Command       string           `json:"command"`
		Status        workflowStatus   `json:"status"`
		ExitCode      int              `json:"exitCode"`
		Awaiting      workflowAwaiting `json:"awaiting,omitempty"`
		Result        any              `json:"result,omitempty"`
		Error         *workflowError   `json:"error,omitempty"`
	}
	return json.Marshal(plainEnvelope{
		SchemaVersion: result.SchemaVersion,
		Command:       result.Command,
		Status:        result.Status,
		ExitCode:      result.ExitCode,
		Awaiting:      result.Awaiting,
		Result:        result.Result,
		Error:         result.Error,
	})
}

// workflowError is the structured error inside a workflowResult.
type workflowError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Policy  string `json:"policy,omitempty"`
}

// outputMode selects how a workflow command formats stdout.
type outputMode int

const (
	outputHuman outputMode = iota
	outputJSON
	outputJSONL
)

// parseOutputMode validates --json and --jsonl against whether the command
// streams run events. Conflicting or unsupported flags fail with exitInvalid.
func parseOutputMode(asJSON, asJSONL, streamsEvents bool) (outputMode, error) {
	if asJSON && asJSONL {
		return outputHuman, usageError{err: errors.New("--json and --jsonl cannot be used together")}
	}
	if asJSON {
		return outputJSON, nil
	}
	if asJSONL {
		if !streamsEvents {
			return outputHuman, usageError{err: errors.New("--jsonl is only supported on commands that stream run events")}
		}
		return outputJSONL, nil
	}
	return outputHuman, nil
}

// usageError marks CLI flag, argument, or strict input-file validation errors
// so they map deterministically to exitInvalid with code "usage".
type usageError struct {
	err error
}

func (failure usageError) Error() string {
	if failure.err == nil {
		return ""
	}
	return failure.err.Error()
}

func (failure usageError) Unwrap() error { return failure.err }

// waitTimeoutError marks a bounded wait that expired before the run finished.
type waitTimeoutError struct {
	err error
}

func (failure waitTimeoutError) Error() string {
	if failure.err == nil {
		return "wait limit exceeded"
	}
	return failure.err.Error()
}

func (failure waitTimeoutError) Unwrap() error { return failure.err }

// workflowOK builds a succeeded --json envelope.
func workflowOK(command string, result any) workflowResult {
	return workflowResult{
		SchemaVersion: workflowSchemaVersion,
		Command:       command,
		Status:        statusOK,
		ExitCode:      exitOK,
		Result:        result,
	}
}

// workflowPausedPlan builds the paused envelope for a noninteractive command
// asked to start a run that planned a task without an explicit plan approval.
func workflowPausedPlan(command string, plan pkgengine.Plan) workflowResult {
	return workflowResult{
		SchemaVersion: workflowSchemaVersion,
		Command:       command,
		Status:        statusPaused,
		ExitCode:      exitPaused,
		Awaiting:      awaitingPlanApproval,
		Result:        plan,
	}
}

// workflowPausedDecision builds the paused envelope for a run waiting at a
// review gate checkpoint.
func workflowPausedDecision(command string, run pkgengine.Run, pending []pkgengine.Decision) workflowResult {
	return workflowResult{
		SchemaVersion: workflowSchemaVersion,
		Command:       command,
		Status:        statusPaused,
		ExitCode:      exitPaused,
		Awaiting:      awaitingDecision,
		Result:        run,
		Pending:       pending,
	}
}

// workflowNeedsInput builds the input-required envelope for a noninteractive
// run stopped because a mid-step decision had no matching explicit answer.
// Callers must cancel the run first, then pass the resulting Run (in state
// "cancelled") and the unanswered decisions as stored when it stopped (state
// "cancelled"). workflowFromRun does not return needs_input directly for a
// still-waiting run.
func workflowNeedsInput(command string, run pkgengine.Run, pending []pkgengine.Decision) workflowResult {
	return workflowResult{
		SchemaVersion: workflowSchemaVersion,
		Command:       command,
		Status:        statusNeedsInput,
		ExitCode:      exitNeedsInput,
		Awaiting:      awaitingDecision,
		Result:        run,
		Pending:       pending,
		Error: &workflowError{
			Code:    "needs_input",
			Message: "run stopped because a mid-step decision requires an explicit answer",
		},
	}
}

// workflowTimedOut builds the envelope of a run cancelled because a limit
// on waiting expired: --timeout, or --wait-timeout for a question mid-step.
func workflowTimedOut(command string, run pkgengine.Run, reason error) workflowResult {
	result := workflowFromError(command, waitTimeoutError{err: reason})
	result.Result = run
	return result
}

// workflowFromRun classifies the outcome of driving a run to a terminal or
// review-gate checkpoint state. Pending approvals and review gates never map
// to exitOK. A RunWaiting run with non-review decisions is not a final outcome
// (mid-step questions cannot outlive the CLI); callers must cancel the run and
// construct the envelope with workflowNeedsInput instead.
func workflowFromRun(command string, run pkgengine.Run, pending []pkgengine.Decision) workflowResult {
	switch run.State {
	case pkgengine.RunCompleted:
		return workflowOK(command, run)
	case pkgengine.RunReviewing:
		return workflowPausedDecision(command, run, pending)
	case pkgengine.RunWaiting:
		if len(pending) > 0 && allReviewDecisions(pending) {
			return workflowPausedDecision(command, run, pending)
		}
		return unfinishedRunResult(command, run)
	case pkgengine.RunCancelled:
		return workflowResult{
			SchemaVersion: workflowSchemaVersion,
			Command:       command,
			Status:        statusCancelled,
			ExitCode:      exitCancelled,
			Result:        run,
			Error: &workflowError{
				Code:    "cancelled",
				Message: "run was cancelled",
			},
		}
	case pkgengine.RunFailed:
		return workflowResult{
			SchemaVersion: workflowSchemaVersion,
			Command:       command,
			Status:        statusFailed,
			ExitCode:      exitFailed,
			Result:        run,
			Error: &workflowError{
				Code:    "run_failed",
				Message: "run failed",
			},
		}
	case pkgengine.RunInterrupted:
		return workflowResult{
			SchemaVersion: workflowSchemaVersion,
			Command:       command,
			Status:        statusFailed,
			ExitCode:      exitFailed,
			Result:        run,
			Error: &workflowError{
				Code:    "run_interrupted",
				Message: "run was interrupted",
			},
		}
	default:
		return unfinishedRunResult(command, run)
	}
}

// unfinishedRunResult reports a run that was still active (or waiting on an
// uncancelled mid-step decision) when the caller stopped following it; it is
// never reported as succeeded.
func unfinishedRunResult(command string, run pkgengine.Run) workflowResult {
	return workflowResult{
		SchemaVersion: workflowSchemaVersion,
		Command:       command,
		Status:        statusFailed,
		ExitCode:      exitFailed,
		Result:        run,
		Error: &workflowError{
			Code:    "internal",
			Message: fmt.Sprintf("run did not finish (state %q)", run.State),
		},
	}
}

func allReviewDecisions(decisions []pkgengine.Decision) bool {
	for _, decision := range decisions {
		if decision.Kind != event.GateReview {
			return false
		}
	}
	return true
}

// workflowFromError maps a Go error to the documented ADR-017 status, exit
// code, and structured error code.
func workflowFromError(command string, err error) workflowResult {
	status, detail := classifyWorkflowError(err)
	return workflowResult{
		SchemaVersion: workflowSchemaVersion,
		Command:       command,
		Status:        status,
		ExitCode:      status.exitCode(),
		Error:         &detail,
	}
}

// classifyWorkflowError classifies an error into a closed workflowStatus and
// structured workflowError. Only waitTimeoutError maps to statusTimedOut; a
// bare or wrapped context.DeadlineExceeded from internal calls maps to
// statusFailed/"internal". ErrSubscriberBehind is handled internally by
// resubscribing and never reaches this classifier.
func classifyWorkflowError(err error) (workflowStatus, workflowError) {
	if err == nil {
		return statusOK, workflowError{}
	}
	var refusal *pkgengine.Refusal
	if errors.As(err, &refusal) {
		code := string(refusal.Code)
		if code == "" {
			code = string(pkgengine.RefusalInvalid)
		}
		return statusInvalid, workflowError{
			Code:    code,
			Policy:  refusal.Policy,
			Message: refusal.Reason,
		}
	}
	var usage usageError
	if errors.As(err, &usage) {
		return statusInvalid, workflowError{Code: "usage", Message: err.Error()}
	}
	var timeout waitTimeoutError
	if errors.As(err, &timeout) {
		return statusTimedOut, workflowError{Code: "timed_out", Message: err.Error()}
	}
	if errors.Is(err, context.Canceled) {
		return statusCancelled, workflowError{Code: "cancelled", Message: err.Error()}
	}
	switch {
	case errors.Is(err, pkgengine.ErrPlanChanged):
		return statusInvalid, workflowError{Code: "plan_changed", Message: err.Error()}
	case errors.Is(err, pkgengine.ErrNotFound):
		return statusInvalid, workflowError{Code: "not_found", Message: err.Error()}
	case errors.Is(err, pkgengine.ErrOperationConflict):
		return statusInvalid, workflowError{Code: "operation_conflict", Message: err.Error()}
	case errors.Is(err, pkgengine.ErrCursorExpired):
		return statusInvalid, workflowError{Code: "cursor_expired", Message: err.Error()}
	case errors.Is(err, domain.ErrInvalid):
		return statusInvalid, workflowError{Code: "invalid", Message: err.Error()}
	case errors.Is(err, pkgengine.ErrDataDirInUse):
		return statusFailed, workflowError{Code: "data_dir_in_use", Message: err.Error()}
	case errors.Is(err, pkgengine.ErrClosed):
		return statusFailed, workflowError{Code: "closed", Message: err.Error()}
	default:
		return statusFailed, workflowError{Code: "internal", Message: err.Error()}
	}
}

// shortestHiddenSecret matches internal/app/checklog.go and applies to every
// output mode (--json, --jsonl, human stdout, and stderr) so 1-5 byte declared
// values neither garble strings nor withhold every JSON result.
const shortestHiddenSecret = 6

// longestPendingOutputLine bounds a line buffered without a newline so a
// stream cannot grow memory without bound, matching internal/app/checklog.go.
const longestPendingOutputLine = 64 << 10

// maxCredentialKeyHoldback caps how many trailing key-like bytes are held
// across a forced drain of an oversized line so a split key such as
// "pass" + "word=hunter2" is still caught while guaranteeing forward progress.
const maxCredentialKeyHoldback = 32

const redactedPlaceholder = "[REDACTED]"

var redactedBytes = []byte(redactedPlaceholder)

// errOutputContainedSecret signals that the final encoded-byte guard found a
// declared secret in serialized JSON or JSONL output.
var errOutputContainedSecret = errors.New("refused to emit encoded JSON containing a declared secret")

// trailingCredentialPattern matches a credential key and separator (plus any
// partial value) at the end of a forced-drain chunk, mirroring
// internal/runtime/runtime.go's secretPattern.
var trailingCredentialPattern = regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password|authorization)(\s*["'=:]+\s*)([^",}\r\n]*)$`)

// trailingCredentialKeyOnlyPattern matches a line ending in a credential key
// and separator with no value yet (e.g. "password=\n"), so a credential value
// placed on the following line is still redacted just as internal/runtime.Redact
// would if given the whole message at once.
var trailingCredentialKeyOnlyPattern = regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password|authorization)(\s*["'=:]+\s*)$`)

// namedSecret pairs a declared secret's name with its resolved value so
// values shorter than shortestHiddenSecret can be reported by name (never
// value) on stderr.
type namedSecret struct {
	name  string
	value string
}

// outputRedactor scrubs both resolved declared secret values and credential
// patterns from every string or JSON value emitted by inkunactl workflow.
type outputRedactor struct {
	// literal replaces every declared secret of at least shortestHiddenSecret
	// bytes in --json and --jsonl string values before encoding.
	literal *strings.Replacer
	// streamSecrets holds declared secrets of at least shortestHiddenSecret
	// bytes for the line-buffered human stdout/stderr writer.
	streamSecrets [][]byte
	// encodedCheckForms holds raw and JSON-escaped forms of every declared
	// secret of at least shortestHiddenSecret bytes for the final byte check.
	encodedCheckForms [][]byte
	// skippedShortNames holds the names of declared secrets whose resolved
	// values were shorter than shortestHiddenSecret, warned once per command.
	skippedShortNames []string
}

// newOutputRedactor constructs a redactor for declared secrets. Values shorter
// than shortestHiddenSecret are skipped across every redaction path (matching
// internal/app/checklog.go) and recorded by name so the CLI warns once on
// stderr. Longer values are ordered first so overlapping substrings are
// replaced whole.
func newOutputRedactor(declared []namedSecret) *outputRedactor {
	unique := make([]string, 0, len(declared)*2)
	seen := make(map[string]struct{}, len(declared)*2)
	shortNames := make([]string, 0)
	seenShort := make(map[string]struct{})
	addForm := func(form string) {
		if len(form) < shortestHiddenSecret {
			return
		}
		if _, ok := seen[form]; ok {
			return
		}
		seen[form] = struct{}{}
		unique = append(unique, form)
	}
	for _, entry := range declared {
		if entry.value == "" {
			continue
		}
		if len(entry.value) < shortestHiddenSecret {
			if entry.name != "" {
				if _, dup := seenShort[entry.name]; !dup {
					seenShort[entry.name] = struct{}{}
					shortNames = append(shortNames, entry.name)
				}
			}
			continue
		}
		addForm(entry.value)
		// Also include the Go %q-escaped inner form so error messages that
		// quote user input (e.g. fmt.Errorf("unknown ... %q", arg)) still
		// redact secrets containing quotes, backslashes, or control characters.
		if quoted := goQuotedInner(entry.value); quoted != "" {
			addForm(quoted)
		}
	}
	slices.Sort(shortNames)
	slices.SortFunc(unique, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	if len(unique) == 0 {
		return &outputRedactor{skippedShortNames: shortNames}
	}
	pairs := make([]string, 0, len(unique)*2)
	streamSecrets := make([][]byte, 0, len(unique))
	checkSeen := make(map[string]struct{}, len(unique)*3)
	checkForms := make([][]byte, 0, len(unique)*3)
	addCheckForm := func(form string) {
		if len(form) < shortestHiddenSecret {
			return
		}
		if _, ok := checkSeen[form]; ok {
			return
		}
		checkSeen[form] = struct{}{}
		checkForms = append(checkForms, []byte(form))
	}
	for _, value := range unique {
		pairs = append(pairs, value, redactedPlaceholder)
		streamSecrets = append(streamSecrets, []byte(value))
		addCheckForm(value)
		if escaped := jsonInnerString(value, false); escaped != "" {
			addCheckForm(escaped)
		}
		if htmlEscaped := jsonInnerString(value, true); htmlEscaped != "" {
			addCheckForm(htmlEscaped)
		}
	}
	return &outputRedactor{
		literal:           strings.NewReplacer(pairs...),
		streamSecrets:     streamSecrets,
		encodedCheckForms: checkForms,
		skippedShortNames: shortNames,
	}
}

// goQuotedInner returns strconv.Quote(value) without its enclosing quotes so
// secrets formatted into errors with %q are still redacted.
func goQuotedInner(value string) string {
	quoted := strconv.Quote(value)
	if len(quoted) < 2 {
		return ""
	}
	return quoted[1 : len(quoted)-1]
}

// jsonInnerString returns the JSON-encoded content of value without its
// enclosing quotes, so a final byte check can detect escaped forms of
// secrets containing quotes, backslashes, or HTML characters.
func jsonInnerString(value string, escapeHTML bool) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(value); err != nil {
		return ""
	}
	encoded := strings.TrimSuffix(buf.String(), "\n")
	if len(encoded) < 2 {
		return ""
	}
	return encoded[1 : len(encoded)-1]
}

// loadConfiguredSecretValues resolves every available value for the secrets
// declared in inkuna.yaml (including MCP server secrets), environment first,
// through secrets.Resolver. A keychain read failure makes that secret
// unavailable and does not fail the command, matching Resolver.Environment.
func loadConfiguredSecretValues(cfg config.Config, resolver secrets.Resolver) []namedSecret {
	names := cfg.SecretNames()
	resolved := make([]namedSecret, 0, len(names))
	for _, name := range names {
		value, _, err := resolver.Resolve(name)
		if err != nil || value == "" {
			continue
		}
		resolved = append(resolved, namedSecret{name: name, value: value})
	}
	return resolved
}

// redactStructuredText applies literal replacement for declared secrets of at
// least shortestHiddenSecret bytes followed by pattern-based redaction for
// JSON string values.
func (redactor *outputRedactor) redactStructuredText(value string) string {
	if value == "" {
		return value
	}
	if redactor != nil && redactor.literal != nil {
		value = redactor.literal.Replace(value)
	}
	return agentruntime.Redact(value)
}

// isCredentialKey reports whether a JSON object key in arbitrary payload data
// (such as a plan document) names a credential whose string value must be
// hidden.
func isCredentialKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	switch lower {
	case "api_key", "apikey", "api-key", "token", "secret", "password", "authorization", "bearer":
		return true
	}
	return strings.HasSuffix(lower, "_token") ||
		strings.HasSuffix(lower, "_secret") ||
		strings.HasSuffix(lower, "_api_key") ||
		strings.HasSuffix(lower, "_password")
}

// redactJSON marshals value, walks its JSON token stream in exact field order
// while scrubbing string values (and replacing string values under credential
// keys) without mutating object keys, and finishes with a byte check over the
// encoded output for both raw and JSON-escaped forms of every declared secret.
// Compact output (indent=false) matches json.NewEncoder byte-for-byte so
// --jsonl lines match `inkunactl run events`.
func (redactor *outputRedactor) redactJSON(value any, indent bool) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON output: %w", err)
	}
	// Match json.NewEncoder's default HTML escaping for compact --jsonl lines
	// so `workflow events --jsonl` and `inkunactl run events` emit identical bytes.
	_, isEnvelope := value.(workflowResult)
	encoded, err := redactor.scrubJSONTokens(raw, indent, !indent, isEnvelope)
	if err != nil {
		return nil, err
	}
	if err := redactor.verifyNoEncodedSecret(encoded); err != nil {
		return nil, err
	}
	return encoded, nil
}

type jsonTokenFrame struct {
	isObject       bool
	count          int
	expectKey      bool
	currentKey     string
	pendingCredKey bool
}

// isClosedEnvelopeMetadata reports whether the current value position in a
// workflowResult envelope holds closed-set or canonical envelope metadata
// (command, status, awaiting, error.code) that must never be mutated to
// "[REDACTED]". If a declared secret collides with one of these values,
// preserving it lets verifyNoEncodedSecret trigger the fail-closed fallback.
func isClosedEnvelopeMetadata(stack []jsonTokenFrame) bool {
	if len(stack) == 1 && stack[0].isObject {
		switch stack[0].currentKey {
		case "command", "status", "awaiting":
			return true
		}
	}
	if len(stack) == 2 && stack[0].isObject && stack[1].isObject {
		return stack[0].currentKey == "error" && stack[1].currentKey == "code"
	}
	return false
}

// scrubJSONTokens walks a valid JSON document token by token, preserving
// original key order, key names, and (for workflowResult envelopes) closed-set
// metadata values while scrubbing string values and values under credential
// keys. Any secret appearing in a key or preserved metadata value is caught by
// verifyNoEncodedSecret.
func (redactor *outputRedactor) scrubJSONTokens(raw []byte, indent, escapeHTML, preserveEnvelopeMeta bool) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var out bytes.Buffer
	out.Grow(len(raw) + 64)
	var stack []jsonTokenFrame

	writeIndent := func(depth int) {
		out.WriteByte('\n')
		for range depth {
			out.WriteString("  ")
		}
	}
	beginValue := func() {
		if len(stack) == 0 {
			return
		}
		top := &stack[len(stack)-1]
		if top.isObject {
			return
		}
		if top.count > 0 {
			out.WriteByte(',')
		}
		if indent {
			writeIndent(len(stack))
		}
	}
	endValue := func() {
		if len(stack) == 0 {
			return
		}
		top := &stack[len(stack)-1]
		top.count++
		if top.isObject {
			top.expectKey = true
			top.currentKey = ""
			top.pendingCredKey = false
		}
	}
	writeEncodedString := func(s string) error {
		var tmp bytes.Buffer
		enc := json.NewEncoder(&tmp)
		enc.SetEscapeHTML(escapeHTML)
		if err := enc.Encode(s); err != nil {
			return fmt.Errorf("encode JSON string: %w", err)
		}
		b := tmp.Bytes()
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		out.Write(b)
		return nil
	}

	for {
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("scan JSON for redaction: %w", err)
		}
		switch typed := tok.(type) {
		case json.Delim:
			switch typed {
			case '{':
				beginValue()
				out.WriteByte('{')
				stack = append(stack, jsonTokenFrame{isObject: true, expectKey: true})
			case '}':
				frame := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if indent && frame.count > 0 {
					writeIndent(len(stack))
				}
				out.WriteByte('}')
				endValue()
			case '[':
				beginValue()
				out.WriteByte('[')
				stack = append(stack, jsonTokenFrame{isObject: false})
			case ']':
				frame := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if indent && frame.count > 0 {
					writeIndent(len(stack))
				}
				out.WriteByte(']')
				endValue()
			}
		case string:
			if len(stack) > 0 && stack[len(stack)-1].isObject && stack[len(stack)-1].expectKey {
				top := &stack[len(stack)-1]
				if top.count > 0 {
					out.WriteByte(',')
				}
				if indent {
					writeIndent(len(stack))
				}
				top.currentKey = typed
				top.pendingCredKey = isCredentialKey(typed)
				if err := writeEncodedString(typed); err != nil {
					return nil, err
				}
				if indent {
					out.WriteString(": ")
				} else {
					out.WriteByte(':')
				}
				top.expectKey = false
				continue
			}
			beginValue()
			val := typed
			switch {
			case preserveEnvelopeMeta && isClosedEnvelopeMetadata(stack):
				// Preserve closed-set envelope metadata so schemaVersion 1
				// clients never see status: "[REDACTED]"; verifyNoEncodedSecret
				// catches any collision and triggers the fail-closed fallback.
			case len(stack) > 0 && stack[len(stack)-1].isObject && stack[len(stack)-1].pendingCredKey && val != "":
				val = redactedPlaceholder
			default:
				val = redactor.redactStructuredText(val)
			}
			if err := writeEncodedString(val); err != nil {
				return nil, err
			}
			endValue()
		case json.Number:
			beginValue()
			out.WriteString(typed.String())
			endValue()
		case bool:
			beginValue()
			if typed {
				out.WriteString("true")
			} else {
				out.WriteString("false")
			}
			endValue()
		case nil:
			beginValue()
			out.WriteString("null")
			endValue()
		default:
			return nil, fmt.Errorf("unexpected JSON token %T", tok)
		}
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// verifyNoEncodedSecret is the final guard over encoded JSON/JSONL bytes,
// checking both the raw and JSON-escaped forms of every declared secret.
func (redactor *outputRedactor) verifyNoEncodedSecret(encoded []byte) error {
	if redactor == nil {
		return nil
	}
	for _, form := range redactor.encodedCheckForms {
		if bytes.Contains(encoded, form) {
			return errOutputContainedSecret
		}
	}
	return nil
}

// redactingWriter is a line-buffered redacting writer modelled on
// internal/app/checklog.go: it holds back trailing bytes that could be the
// prefix of a declared secret across Write calls, replaces literal secrets
// before splitting lines, preserves credential-pattern context across both
// ordinary newlines ("password=\nhunter2") and forced drains of oversized
// lines, and applies internal/runtime.Redact to each completed line. Call
// Flush to emit any trailing partial line.
type redactingWriter struct {
	mu                       sync.Mutex
	dst                      io.Writer
	redactor                 *outputRedactor
	pending                  []byte
	suppressValue            bool
	suppressNeedsPlaceholder bool
}

func (writer *redactingWriter) Write(data []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if writer.dst == nil {
		return len(data), nil
	}
	writer.pending = append(writer.pending, data...)
	if err := writer.drain(false); err != nil {
		return 0, err
	}
	return len(data), nil
}

// Flush writes any buffered bytes that did not end in a newline, after
// applying both literal and pattern-based redaction.
func (writer *redactingWriter) Flush() error {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if writer.dst == nil {
		writer.pending = nil
		writer.suppressValue = false
		writer.suppressNeedsPlaceholder = false
		return nil
	}
	return writer.drain(true)
}

func (writer *redactingWriter) drain(final bool) error {
	if writer.redactor != nil {
		for _, value := range writer.redactor.streamSecrets {
			if bytes.Contains(writer.pending, value) {
				writer.pending = bytes.ReplaceAll(writer.pending, value, redactedBytes)
			}
		}
	}
	for {
		if writer.suppressValue {
			done, err := writer.consumeSuppressed(final)
			if err != nil {
				return err
			}
			if done {
				return nil
			}
		}
		ready := len(writer.pending)
		if !final {
			ready -= writer.heldBack()
		}
		end := bytes.IndexByte(writer.pending[:ready], '\n')
		if end >= 0 {
			line := writer.pending[:end+1]
			if err := writer.emit(line); err != nil {
				return err
			}
			body := bytes.TrimRight(line, "\r\n")
			if trailingCredentialKeyOnlyPattern.Match(body) {
				writer.suppressValue = true
				writer.suppressNeedsPlaceholder = true
			}
			writer.pending = writer.pending[end+1:]
			continue
		}
		if ready > 0 && final {
			if err := writer.emit(writer.pending[:ready]); err != nil {
				return err
			}
			writer.pending = writer.pending[ready:]
		} else if !final && ready > longestPendingOutputLine {
			if err := writer.forcedDrain(ready); err != nil {
				return err
			}
		}
		break
	}
	if len(writer.pending) == 0 {
		writer.pending = nil
	}
	return nil
}

// consumeSuppressed drops continuation bytes of a credential value whose key
// appeared on the previous line or forced chunk, up to the next secretPattern
// delimiter (", }, \r, or \n). It returns done=true when pending is emptied.
func (writer *redactingWriter) consumeSuppressed(final bool) (bool, error) {
	if len(writer.pending) == 0 {
		if final {
			writer.suppressValue = false
			writer.suppressNeedsPlaceholder = false
		}
		return true, nil
	}
	delim := bytes.IndexAny(writer.pending, "\",}\r\n")
	if delim < 0 {
		if writer.suppressNeedsPlaceholder {
			if _, err := writer.dst.Write(redactedBytes); err != nil {
				return false, err
			}
			writer.suppressNeedsPlaceholder = false
		}
		writer.pending = nil
		if final {
			writer.suppressValue = false
		}
		return true, nil
	}
	if delim > 0 && writer.suppressNeedsPlaceholder {
		if _, err := writer.dst.Write(redactedBytes); err != nil {
			return false, err
		}
	}
	writer.pending = writer.pending[delim:]
	writer.suppressValue = false
	writer.suppressNeedsPlaceholder = false
	return false, nil
}

// forcedDrain flushes an oversized line chunk without letting a credential
// pattern split across the cut leak its value in the next Write.
func (writer *redactingWriter) forcedDrain(ready int) error {
	chunk := writer.pending[:ready]
	if loc := trailingCredentialPattern.FindSubmatchIndex(chunk); loc != nil {
		// loc[0] is the start of the match; loc[5] is the end of the separator
		// group (group 2). Emit everything before the match redacted, emit the
		// key+separator and [REDACTED], then suppress continuation bytes until
		// a secretPattern delimiter arrives.
		prefix := chunk[:loc[0]]
		keyAndSep := chunk[loc[0]:loc[5]]
		if len(prefix) > 0 {
			if err := writer.emit(prefix); err != nil {
				return err
			}
		}
		if _, err := writer.dst.Write(keyAndSep); err != nil {
			return err
		}
		if _, err := writer.dst.Write(redactedBytes); err != nil {
			return err
		}
		writer.pending = writer.pending[ready:]
		writer.suppressValue = true
		writer.suppressNeedsPlaceholder = false
		return nil
	}
	// Hold back a small trailing key-like suffix (e.g. "pass" before
	// "word=secret") so a credential key split across the forced cut is still
	// recognized when the next chunk arrives.
	cut := ready - credentialKeyHoldback(chunk)
	if cut <= 0 {
		cut = ready
	}
	if err := writer.emit(chunk[:cut]); err != nil {
		return err
	}
	writer.pending = writer.pending[cut:]
	return nil
}

// credentialKeyHoldback returns how many trailing bytes (up to
// maxCredentialKeyHoldback) could be the start of a credential key and
// separator waiting for the next Write.
func credentialKeyHoldback(chunk []byte) int {
	limit := min(len(chunk), maxCredentialKeyHoldback)
	held := 0
	for held < limit {
		b := chunk[len(chunk)-1-held]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '-' || b == ' ' || b == '\t' || b == '"' || b == '\'' || b == '=' || b == ':' {
			held++
			continue
		}
		break
	}
	if held >= len(chunk) {
		return 0
	}
	return held
}

// heldBack reports how many trailing bytes in pending match the prefix of a
// declared secret and must wait for subsequent writes, mirroring checkLog.
func (writer *redactingWriter) heldBack() int {
	if writer.redactor == nil {
		return 0
	}
	held := 0
	for _, value := range writer.redactor.streamSecrets {
		for length := min(len(value)-1, len(writer.pending)); length > held; length-- {
			if bytes.HasSuffix(writer.pending, value[:length]) {
				held = length
				break
			}
		}
	}
	return held
}

func (writer *redactingWriter) emit(chunk []byte) error {
	_, err := io.WriteString(writer.dst, agentruntime.Redact(string(chunk)))
	return err
}

// workflowStreams enforces ADR-017's stdout/stderr separation and redaction
// across --json, --jsonl, and default human output modes.
type workflowStreams struct {
	mode        outputMode
	stdout      io.Writer
	humanStdout *redactingWriter
	stderr      *redactingWriter
	// stopping is closed once the command is stopped, after which stderr is
	// not waited for without end.
	stopping chan struct{}
	stopOnce sync.Once
	redactor *outputRedactor
	warnOnce sync.Once
}

func newWorkflowStreams(mode outputMode, stdout, stderr io.Writer, redactor *outputRedactor) *workflowStreams {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if redactor == nil {
		redactor = newOutputRedactor(nil)
	}
	stopping := make(chan struct{})
	return &workflowStreams{
		mode:        mode,
		stdout:      stdout,
		humanStdout: &redactingWriter{dst: stdout, redactor: redactor},
		stderr:      &redactingWriter{dst: &stoppableWriter{dst: stderr, stopping: stopping}, redactor: redactor},
		stopping:    stopping,
		redactor:    redactor,
	}
}

// warnShortSecrets writes one stderr warning per command for each declared
// secret whose resolved value was shorter than shortestHiddenSecret, naming
// the secret and never its value.
func (streams *workflowStreams) warnShortSecrets() {
	if streams.redactor == nil || len(streams.redactor.skippedShortNames) == 0 {
		return
	}
	streams.warnOnce.Do(func() {
		for _, name := range streams.redactor.skippedShortNames {
			_, _ = fmt.Fprintf(streams.stderr, "inkunactl: secret %s is shorter than %d bytes and is not hidden in output\n", name, shortestHiddenSecret)
		}
		_ = streams.stderr.Flush()
	})
}

// stopWaiting says the command was stopped: from now on a write to stderr
// has noticeGrace to be taken.
func (streams *workflowStreams) stopWaiting() {
	streams.stopOnce.Do(func() { close(streams.stopping) })
}

// stoppableWriter is a stderr that cannot hold up a stopped command. A full
// pipe nobody reads blocks a write, as it does for any program, until the
// command is stopped. The write then has noticeGrace more, after which it is
// left behind and everything after it is dropped, so the command still
// reports its result and exits. Its caller writes one thing at a time.
type stoppableWriter struct {
	dst       io.Writer
	stopping  <-chan struct{}
	abandoned bool
}

func (writer *stoppableWriter) Write(data []byte) (int, error) {
	if writer.abandoned {
		return len(data), nil
	}
	type outcome struct {
		written int
		err     error
	}
	done := make(chan outcome, 1)
	// A copy, since a write left behind outlives this call.
	kept := bytes.Clone(data)
	go func() {
		written, err := writer.dst.Write(kept)
		done <- outcome{written, err}
	}()
	select {
	case result := <-done:
		return result.written, result.err
	case <-writer.stopping:
	}
	select {
	case result := <-done:
		return result.written, result.err
	case <-time.After(noticeGrace):
		writer.abandoned = true
		return len(data), nil
	}
}

// diagnostic writes progress, prompts, warnings, or resume instructions to
// stderr with secret redaction, never to stdout.
func (streams *workflowStreams) diagnostic(format string, args ...any) error {
	streams.warnShortSecrets()
	line := fmt.Sprintf(format, args...)
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	if _, err := io.WriteString(streams.stderr, line); err != nil {
		return err
	}
	return streams.stderr.Flush()
}

// writeHuman writes primary human-readable command output to stdout with
// secret redaction.
func (streams *workflowStreams) writeHuman(format string, args ...any) error {
	streams.warnShortSecrets()
	if _, err := fmt.Fprintf(streams.humanStdout, format, args...); err != nil {
		return err
	}
	return streams.humanStdout.Flush()
}

// writeJSONResult writes the single --json envelope to stdout, redacted, and
// returns nil when result.ExitCode == exitOK or a silent exitError with
// result.ExitCode otherwise (so main does not duplicate the error on stderr).
// If redacting or encoding result fails, writeJSONResult fails closed by
// writing one minimal failed fallback envelope checked against
// verifyNoEncodedSecret and returning a silent exitError(exitFailed).
func (streams *workflowStreams) writeJSONResult(result workflowResult) error {
	streams.warnShortSecrets()
	data, err := streams.redactor.redactJSON(result, true)
	if err != nil {
		return streams.writeJSONFallback(result.Command, err)
	}
	if _, err := streams.stdout.Write(data); err != nil {
		return err
	}
	if result.ExitCode != exitOK {
		return exitError{code: result.ExitCode}
	}
	return nil
}

// writeJSONFallback emits a safe minimal failed envelope without the offending
// payload and verifies it contains no declared secret before writing to stdout.
// If a declared secret collides with the standard "internal" error code or
// message, it tries an alternate open-set error code ("output_withheld"); if
// even that collides with a required envelope keyword, it withholds stdout
// rather than leaking the secret.
func (streams *workflowStreams) writeJSONFallback(command string, cause error) error {
	message := "output withheld: failed to encode JSON result"
	if errors.Is(cause, errOutputContainedSecret) {
		message = "output withheld: it contained a declared secret"
	}
	candidates := []workflowResult{
		{
			SchemaVersion: workflowSchemaVersion,
			Command:       command,
			Status:        statusFailed,
			ExitCode:      exitFailed,
			Error: &workflowError{
				Code:    "internal",
				Message: message,
			},
		},
		{
			SchemaVersion: workflowSchemaVersion,
			Command:       command,
			Status:        statusFailed,
			ExitCode:      exitFailed,
			Error: &workflowError{
				Code:    "output_withheld",
				Message: "output withheld",
			},
		},
	}
	for _, candidate := range candidates {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(candidate); encErr != nil {
			continue
		}
		if err := streams.redactor.verifyNoEncodedSecret(buf.Bytes()); err != nil {
			continue
		}
		if _, writeErr := streams.stdout.Write(buf.Bytes()); writeErr != nil {
			return writeErr
		}
		return exitError{code: exitFailed}
	}
	_ = streams.diagnostic("inkunactl: output withheld: fallback envelope contained a declared secret")
	return exitError{code: exitFailed}
}

// writeEvent writes one raw pkg/event.Event as a compact JSON line to stdout
// (redacted of any declared secret values), flushing immediately if supported.
// On redaction or encoding failure, nothing is written to stdout, a redacted
// diagnostic is written to stderr, and a silent exitError(exitFailed) stops
// the stream.
func (streams *workflowStreams) writeEvent(ev event.Event) error {
	streams.warnShortSecrets()
	data, err := streams.redactor.redactJSON(ev, false)
	if err != nil {
		message := "event withheld: failed to encode event"
		if errors.Is(err, errOutputContainedSecret) {
			message = "event withheld: it contained a declared secret"
		}
		_ = streams.diagnostic("inkunactl: %s", message)
		return exitError{code: exitFailed}
	}
	if _, err := streams.stdout.Write(data); err != nil {
		return err
	}
	if flusher, ok := streams.stdout.(interface{ Flush() error }); ok {
		return flusher.Flush()
	}
	return nil
}

// fail reports an error according to the active output mode:
//   - --json: writes the structured workflowResult envelope to stdout and
//     returns a silent exitError with the classified exit code.
//   - --jsonl / human: writes a redacted diagnostic line to stderr and returns
//     a silent exitError with the classified exit code.
func (streams *workflowStreams) fail(command string, err error) error {
	streams.warnShortSecrets()
	result := workflowFromError(command, err)
	if streams.mode == outputJSON {
		return streams.writeJSONResult(result)
	}
	message := ""
	if result.Error != nil {
		message = result.Error.Message
		if result.Error.Policy != "" {
			message = fmt.Sprintf("refused by policy %q: %s", result.Error.Policy, message)
		}
	}
	if message != "" {
		_ = streams.diagnostic("inkunactl: %s", message)
	}
	return exitError{code: result.ExitCode}
}
