package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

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
// run is the Run in state "cancelled" and pending holds the unanswered
// decisions as stored when it stopped (state "cancelled").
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

// workflowFromRun classifies the outcome of driving a run to a terminal or
// checkpoint state. Pending approvals and review gates never map to exitOK.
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
		return workflowNeedsInput(command, run, pending)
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
		// A run still active when the caller stopped following it is never
		// reported as succeeded.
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
// structured workflowError. ErrSubscriberBehind is handled internally by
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
	if errors.As(err, &timeout) || errors.Is(err, context.DeadlineExceeded) {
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

// shortestHiddenSecret matches internal/app/checklog.go so short values do
// not garble ordinary CLI text.
const shortestHiddenSecret = 6

// longestPendingOutputLine bounds a line buffered without a newline so a
// stream cannot grow memory without bound, matching internal/app/checklog.go.
const longestPendingOutputLine = 64 << 10

const redactedPlaceholder = "[REDACTED]"

var redactedBytes = []byte(redactedPlaceholder)

// outputRedactor scrubs both resolved declared secret values and credential
// patterns from every string or JSON value emitted by inkunactl workflow.
type outputRedactor struct {
	literal    *strings.Replacer
	rawSecrets [][]byte
	// encodedCheckForms holds both raw and JSON-escaped forms of each secret
	// for the final byte check over encoded JSON and JSONL output.
	encodedCheckForms [][]byte
}

// newOutputRedactor constructs a redactor for declared secret values. Values
// shorter than shortestHiddenSecret are skipped, and longer values are
// replaced before shorter ones so a secret containing another as a substring
// is removed whole.
func newOutputRedactor(values []string) *outputRedactor {
	unique := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if len(value) < shortestHiddenSecret {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	slices.SortFunc(unique, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	if len(unique) == 0 {
		return &outputRedactor{}
	}
	pairs := make([]string, 0, len(unique)*2)
	rawSecrets := make([][]byte, 0, len(unique))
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
		rawSecrets = append(rawSecrets, []byte(value))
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
		rawSecrets:        rawSecrets,
		encodedCheckForms: checkForms,
	}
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
func loadConfiguredSecretValues(cfg config.Config, resolver secrets.Resolver) []string {
	names := cfg.SecretNames()
	values := make([]string, 0, len(names))
	for _, name := range names {
		value, _, err := resolver.Resolve(name)
		if err != nil || value == "" {
			continue
		}
		values = append(values, value)
	}
	return values
}

// text applies literal secret replacement followed by pattern-based redaction.
func (redactor *outputRedactor) text(value string) string {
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

// redactJSON redacts string values inside the structured representation before
// encoding (never running regexes over encoded bytes, so JSON structure stays
// valid and JSON-escaped secrets are still found), then runs a final byte
// check over the encoded output for both raw and JSON-escaped forms of every
// declared secret.
func (redactor *outputRedactor) redactJSON(value any, indent bool) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON output: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode JSON for redaction: %w", err)
	}
	sanitized := redactor.scrubValue(tree)
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if indent {
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(sanitized); err != nil {
		return nil, fmt.Errorf("encode redacted JSON output: %w", err)
	}
	encoded := buffer.Bytes()
	if err := redactor.verifyNoEncodedSecret(encoded); err != nil {
		return nil, err
	}
	return encoded, nil
}

// verifyNoEncodedSecret is the final guard over encoded JSON/JSONL bytes,
// checking both the raw and JSON-escaped forms of every declared secret.
func (redactor *outputRedactor) verifyNoEncodedSecret(encoded []byte) error {
	if redactor == nil {
		return nil
	}
	for _, form := range redactor.encodedCheckForms {
		if bytes.Contains(encoded, form) {
			return errors.New("refused to emit encoded JSON containing a declared secret")
		}
	}
	return nil
}

func (redactor *outputRedactor) scrubValue(value any) any {
	switch typed := value.(type) {
	case string:
		return redactor.text(typed)
	case []any:
		for i, item := range typed {
			typed[i] = redactor.scrubValue(item)
		}
		return typed
	case map[string]any:
		for key, item := range typed {
			if str, ok := item.(string); ok && isCredentialKey(key) && str != "" {
				typed[key] = redactedPlaceholder
				continue
			}
			typed[key] = redactor.scrubValue(item)
		}
		return typed
	default:
		return value
	}
}

// redactingWriter is a line-buffered redacting writer modelled on
// internal/app/checklog.go: it holds back trailing bytes that could be the
// prefix of a declared secret across Write calls, replaces literal secrets
// before splitting lines, and applies internal/runtime.Redact to each
// completed line. Call Flush to emit any trailing partial line.
type redactingWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	redactor *outputRedactor
	pending  []byte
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
		return nil
	}
	return writer.drain(true)
}

func (writer *redactingWriter) drain(final bool) error {
	if writer.redactor != nil {
		for _, value := range writer.redactor.rawSecrets {
			if bytes.Contains(writer.pending, value) {
				writer.pending = bytes.ReplaceAll(writer.pending, value, redactedBytes)
			}
		}
	}
	ready := len(writer.pending)
	if !final {
		ready -= writer.heldBack()
	}
	for {
		end := bytes.IndexByte(writer.pending[:ready], '\n')
		if end < 0 {
			break
		}
		if err := writer.emit(writer.pending[:end+1]); err != nil {
			return err
		}
		writer.pending = writer.pending[end+1:]
		ready -= end + 1
	}
	if ready > 0 && (final || ready > longestPendingOutputLine) {
		if err := writer.emit(writer.pending[:ready]); err != nil {
			return err
		}
		writer.pending = writer.pending[ready:]
	}
	if len(writer.pending) == 0 {
		writer.pending = nil
	}
	return nil
}

// heldBack reports how many trailing bytes in pending match the prefix of a
// declared secret and must wait for subsequent writes, mirroring checkLog.
func (writer *redactingWriter) heldBack() int {
	if writer.redactor == nil {
		return 0
	}
	held := 0
	for _, value := range writer.redactor.rawSecrets {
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
	redactor    *outputRedactor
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
	return &workflowStreams{
		mode:        mode,
		stdout:      stdout,
		humanStdout: &redactingWriter{dst: stdout, redactor: redactor},
		stderr:      &redactingWriter{dst: stderr, redactor: redactor},
		redactor:    redactor,
	}
}

// diagnostic writes progress, prompts, warnings, or resume instructions to
// stderr with secret redaction, never to stdout.
func (streams *workflowStreams) diagnostic(format string, args ...any) error {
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
	if _, err := fmt.Fprintf(streams.humanStdout, format, args...); err != nil {
		return err
	}
	return streams.humanStdout.Flush()
}

// writeJSONResult writes the single --json envelope to stdout, redacted, and
// returns nil when result.ExitCode == exitOK or a silent exitError with
// result.ExitCode otherwise (so main does not duplicate the error on stderr).
func (streams *workflowStreams) writeJSONResult(result workflowResult) error {
	data, err := streams.redactor.redactJSON(result, true)
	if err != nil {
		return err
	}
	if _, err := streams.stdout.Write(data); err != nil {
		return err
	}
	if result.ExitCode != exitOK {
		return exitError{code: result.ExitCode}
	}
	return nil
}

// writeEvent writes one raw pkg/event.Event as a compact JSON line to stdout
// (redacted of any declared secret values), flushing immediately if supported.
func (streams *workflowStreams) writeEvent(ev event.Event) error {
	data, err := streams.redactor.redactJSON(ev, false)
	if err != nil {
		return err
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
