package event

import (
	"bytes"
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.jsonl from goldenEvents")

const goldenPath = "testdata/golden.jsonl"

func int64p(value int64) *int64 { return &value }

func intp(value int) *int { return &value }

// goldenEvents are one event of each shape the envelope publishes. A change
// to the JSON they marshal to is a change to the public format: it fails
// TestTheEnvelopeMatchesItsGoldenFixture until the fixture is rewritten
// with -update, which a reviewer then sees.
func goldenEvents() []Event {
	base := func(sequence int64, kind Kind) Event {
		return Event{
			SchemaVersion: SchemaVersion, Installation: "3f2a", Run: "run-1", Sequence: sequence,
			Time: "2026-12-15T09:00:00.000000000Z", Kind: kind, Project: "project", Task: "task-1", Round: 1,
			Stage: "implement", Attempt: "run-1-implement", AttemptNumber: 1, AttemptSequence: sequence, Runtime: "claude",
		}
	}
	started := base(1, KindStageStarted)
	tool := base(2, KindStageTool)
	tool.Parent, tool.Tool, tool.Model = 1, "Read", "claude-sonnet-5-5"
	tool.Refs = &Refs{Paths: []string{"internal/app.go"}}
	usage := base(3, KindStageUsage)
	usage.Parent = 1
	usage.Usage = &Usage{InputTokens: 100, CacheWriteTokens: 15, CacheReadTokens: 50, OutputTokens: 20, Turns: 2, CostMicros: int64p(12_500), CostSource: CostReported}
	warning := base(4, KindStageWarning)
	warning.Parent, warning.Error = 1, &Error{Code: CodeWorkerStderr}
	file := base(5, KindStageFile)
	file.Parent, file.Refs = 1, &Refs{Artifacts: []string{"sha256:abc"}}
	finished := base(6, KindStageFinished)
	finished.Parent, finished.Outcome, finished.DurationMs, finished.Error = 1, OutcomeFailed, int64p(7_500), &Error{Code: CodeWorkerExited}
	succeeded := base(7, KindStageFinished)
	succeeded.Parent, succeeded.Outcome, succeeded.DurationMs = 1, OutcomeSucceeded, int64p(0)
	write := base(8, KindTrackerWrite)
	write.Parent, write.Tracker = 1, &Tracker{Tracker: "github", Action: "comment", Issue: "#64", Outcome: "applied"}
	other := base(9, KindStageOther)
	other.Parent = 1
	result := base(10, KindStageResult)
	result.Parent = 1
	runEvent := func(sequence int64, kind Kind) Event {
		return Event{SchemaVersion: SchemaVersion, Installation: "3f2a", Run: "run-1", Sequence: sequence,
			Time: "2026-12-15T09:00:00.000000000Z", Kind: kind, Project: "project", Task: "task-1", Round: 1}
	}
	waiting := runEvent(11, KindRunWaiting)
	waiting.Gate = &Gate{Kind: GatePermission, Stage: "implement", ID: "input-1"}
	decided := runEvent(12, KindRunDecided)
	decided.Parent, decided.Gate = 11, &Gate{Kind: GatePermission, Stage: "implement", ID: "input-1", Verdict: VerdictGranted}
	runFinished := runEvent(13, KindRunFinished)
	runFinished.Outcome, runFinished.DurationMs, runFinished.ActiveMs = OutcomeSucceeded, int64p(60_000), int64p(42_000)
	passed := base(14, KindStageResult)
	passed.Stage, passed.Attempt, passed.Runtime, passed.AttemptSequence = "verify", "run-1-verify", "", 1
	passed.Parent, passed.Check = 13, &Check{Position: 1, DurationMs: 2_400, ExitCode: intp(0)}
	failed := base(15, KindStageError)
	failed.Stage, failed.Attempt, failed.Runtime, failed.AttemptSequence = "verify", "run-1-verify", "", 3
	failed.Parent, failed.Error, failed.Check = 13, &Error{Code: CodeUnknown}, &Check{Position: 2, DurationMs: 900, ExitCode: intp(1)}
	unstarted := base(16, KindStageError)
	unstarted.Stage, unstarted.Attempt, unstarted.Runtime, unstarted.AttemptSequence = "verify", "run-1-verify", "", 5
	unstarted.Parent, unstarted.Error, unstarted.Check = 13, &Error{Code: CodeUnknown}, &Check{Position: 3, DurationMs: 0}
	limited := runEvent(17, KindRunLimited)
	limited.Limit = &Limit{Name: "cost", Max: 20_000_000, Used: 20_410_000, Unpriced: 2}
	queued := runEvent(18, KindRunQueued)
	dequeued := runEvent(19, KindRunDequeued)
	runStarted := runEvent(20, KindRunStarted)
	runStarted.Round, runStarted.Cause = 2, CauseChecks
	return []Event{started, tool, usage, warning, file, finished, succeeded, write, other, result, waiting, decided, runFinished, passed, failed, unstarted, limited, queued, dequeued, runStarted}
}

func TestTheEnvelopeMatchesItsGoldenFixture(t *testing.T) {
	t.Parallel()
	var buffer bytes.Buffer
	for _, event := range goldenEvents() {
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		buffer.Write(append(line, '\n'))
	}
	if *update {
		if err := os.WriteFile(goldenPath, buffer.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(golden, buffer.Bytes()) {
		t.Fatalf("the envelope's JSON changed; if that is meant, change SchemaVersion if ADR-009 says so and run go test ./pkg/event -run Golden -update\ngot:\n%s\nwant:\n%s", buffer.Bytes(), golden)
	}
	// Each line reads back into the same event, unknown fields aside.
	for index, line := range bytes.Split(bytes.TrimSpace(golden), []byte("\n")) {
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(event, goldenEvents()[index]) {
			t.Errorf("line %d reads back as %+v", index+1, event)
		}
	}
}

// stringFields says what each string field of the envelope holds. A field
// that could hold text from a run would let a transcript leave the
// machine, so a new string field fails this test until it is classified
// here, as an ID, a name from the configuration or the plan, a code from a
// closed set, a time, a digest, or a relative path.
var stringFields = map[string]string{
	"Event.Installation": "id", "Event.Run": "id", "Event.Time": "time", "Event.Kind": "code",
	"Event.Project": "id", "Event.Task": "id", "Event.Stage": "name", "Event.Attempt": "id",
	"Event.Runtime": "name", "Event.Model": "name", "Event.Outcome": "code", "Event.Tool": "name",
	"Error.Code": "code", "Usage.CostSource": "code",
	"Refs.Artifacts": "digest", "Refs.Paths": "relative path",
	"Gate.Kind": "code", "Gate.Stage": "name", "Gate.ID": "id", "Gate.Verdict": "code",
	"Tracker.Tracker": "name", "Tracker.Action": "code", "Tracker.Issue": "id", "Tracker.Outcome": "code",
	"Limit.Name": "code", "Event.Cause": "code",
	"Correlation.Operation": "id", "Correlation.A2ATask": "id", "Correlation.A2AContext": "id", "Correlation.Call": "id",
}

func TestEveryStringFieldIsAFactNotText(t *testing.T) {
	t.Parallel()
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for field := range typ.Fields() {
			name := typ.Name() + "." + field.Name
			kind := field.Type
			for kind.Kind() == reflect.Pointer || kind.Kind() == reflect.Slice {
				kind = kind.Elem()
			}
			if kind.Kind() == reflect.String {
				if _, ok := stringFields[name]; !ok {
					t.Errorf("%s is a string the envelope does not classify: say in stringFields what it holds, and never text from a run", name)
				}
				continue
			}
			walk(kind)
		}
	}
	walk(reflect.TypeFor[Event]())
}

// The package is a leaf, so every reader can import it without the rest of
// Inkuna.
func TestThePackageImportsNothingElseFromInkuna(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Fatalf("list the package's dependencies: %v", err)
	}
	for dependency := range strings.FieldsSeq(string(out)) {
		if strings.HasPrefix(dependency, "github.com/inkuna-ai/") && dependency != "github.com/inkuna-ai/inkuna/pkg/event" {
			t.Errorf("pkg/event depends on %s", dependency)
		}
	}
}

func TestTheClosedSetsHaveNoRepeats(t *testing.T) {
	t.Parallel()
	codes := map[ErrorCode]bool{}
	for _, code := range ErrorCodes() {
		if codes[code] {
			t.Errorf("%s is listed twice", code)
		}
		codes[code] = true
	}
	verdicts := map[Verdict]bool{}
	for _, verdict := range Verdicts() {
		if verdicts[verdict] {
			t.Errorf("%s is listed twice", verdict)
		}
		verdicts[verdict] = true
	}
	gates := map[GateKind]bool{}
	for _, kind := range GateKinds() {
		if gates[kind] {
			t.Errorf("%s is listed twice", kind)
		}
		gates[kind] = true
	}
	outcomes := map[Outcome]bool{}
	for _, outcome := range Outcomes() {
		if outcomes[outcome] {
			t.Errorf("%s is listed twice", outcome)
		}
		outcomes[outcome] = true
	}
}

// Kinds is every Kind constant the package declares, once each, so a kind
// added later cannot be left out of what config and sinks accept.
func TestKindsListsEveryKindDeclared(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "event.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[Kind]bool{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			if ident, ok := value.Type.(*ast.Ident); !ok || ident.Name != "Kind" {
				continue
			}
			for _, literal := range value.Values {
				unquoted, err := strconv.Unquote(literal.(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				declared[Kind(unquoted)] = true
			}
		}
	}
	listed := map[Kind]bool{}
	for _, kind := range Kinds() {
		if listed[kind] {
			t.Errorf("%s is listed twice", kind)
		}
		listed[kind] = true
		if !declared[kind] {
			t.Errorf("%s is listed but not declared", kind)
		}
	}
	for kind := range declared {
		if !listed[kind] {
			t.Errorf("%s is declared but Kinds does not list it", kind)
		}
	}
}
