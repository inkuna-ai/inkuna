package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/catalog"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/rules"
)

var updateShapes = flag.Bool("update", false, "record the documents' new keys in testdata/documents")

// documentTypes is the view each kind's body is written from.
var documentTypes = map[DocumentKind]reflect.Type{
	DocumentRun:                reflect.TypeFor[app.WorkflowRunView](),
	DocumentRuns:               reflect.TypeFor[[]app.WorkflowRunView](),
	DocumentRunTask:            reflect.TypeFor[domain.TaskSpec](),
	DocumentStepContext:        reflect.TypeFor[app.StepContextView](),
	DocumentArtifacts:          reflect.TypeFor[[]app.ArtifactView](),
	DocumentArtifact:           reflect.TypeFor[app.ArtifactView](),
	DocumentGateArtifacts:      reflect.TypeFor[[]app.GateStep](),
	DocumentRounds:             reflect.TypeFor[[]app.RoundView](),
	DocumentFailure:            reflect.TypeFor[app.RunFailureView](),
	DocumentReview:             reflect.TypeFor[app.ReviewView](),
	DocumentResume:             reflect.TypeFor[app.ResumeView](),
	DocumentMessages:           reflect.TypeFor[[]app.RunTaskView](),
	DocumentThreads:            reflect.TypeFor[[]app.ThreadView](),
	DocumentThread:             reflect.TypeFor[app.ThreadDetailView](),
	DocumentPlanScreen:         reflect.TypeFor[app.WorkflowPlanView](),
	DocumentRerun:              reflect.TypeFor[app.RerunView](),
	DocumentRerunOutlook:       reflect.TypeFor[app.RerunRevision](),
	DocumentRuleEdits:          reflect.TypeFor[app.RuleEditsView](),
	DocumentConfiguration:      reflect.TypeFor[app.ConfigurationView](),
	DocumentRuntimes:           reflect.TypeFor[[]app.RuntimeView](),
	DocumentRunUsage:           reflect.TypeFor[app.RunUsageView](),
	DocumentTaskCost:           reflect.TypeFor[domain.TaskCost](),
	DocumentPeriodCost:         reflect.TypeFor[domain.PeriodCost](),
	DocumentLinearIssue:        reflect.TypeFor[app.LinearIssueView](),
	DocumentStoryDone:          reflect.TypeFor[app.StoryDoneView](),
	DocumentTrackerChange:      reflect.TypeFor[app.TrackerChangeView](),
	DocumentAgents:             reflect.TypeFor[[]app.AgentView](),
	DocumentAgentDefinition:    reflect.TypeFor[agent.Definition](),
	DocumentAgent:              reflect.TypeFor[app.AgentView](),
	DocumentRemoteAgents:       reflect.TypeFor[[]app.RemoteAgentView](),
	DocumentRemoteAgentPreview: reflect.TypeFor[app.RemoteAgentPreview](),
	DocumentCatalog:            reflect.TypeFor[app.CatalogListing](),
	DocumentCatalogResult:      reflect.TypeFor[catalog.Result](),
	DocumentRules:              reflect.TypeFor[app.RulesView](),
	DocumentStageLibrary:       reflect.TypeFor[app.StageLibraryView](),
	DocumentRulesCheck:         reflect.TypeFor[app.RulesProblem](),
	DocumentRulesDocument:      reflect.TypeFor[rules.Document](),
	DocumentDocGraph:           reflect.TypeFor[app.DocGraphView](),
	DocumentDashboard:          reflect.TypeFor[app.Dashboard](),
}

// writesItsFields are the json.Marshalers that write their own fields, only
// filling the fractions in from the integers (ADR-018), so their keys are
// their fields'.
var writesItsFields = []reflect.Type{reflect.TypeFor[domain.Usage](), reflect.TypeFor[domain.Cost](), reflect.TypeFor[domain.CostTotal](), reflect.TypeFor[domain.CallTotals]()}

// keyPaths lists every key a value of typ writes as JSON, by its path from
// the document's root: "steps[].id" is the id of each element of steps.
// A type that writes itself (a time, raw JSON, a json.Marshaler) is one key,
// unless it writes its own fields.
func keyPaths(typ reflect.Type) []string {
	var paths []string
	var walk func(reflect.Type, string, []reflect.Type)
	walk = func(typ reflect.Type, prefix string, seen []reflect.Type) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if (typ.Implements(reflect.TypeFor[json.Marshaler]()) || reflect.PointerTo(typ).Implements(reflect.TypeFor[json.Marshaler]())) && !slices.Contains(writesItsFields, typ) {
			return
		}
		switch typ.Kind() {
		case reflect.Slice, reflect.Array:
			if typ.Elem().Kind() != reflect.Uint8 {
				walk(typ.Elem(), prefix+"[]", seen)
			}
			return
		case reflect.Map:
			walk(typ.Elem(), prefix+"{}", seen)
			return
		case reflect.Struct:
		default:
			return
		}
		// A type that holds itself, such as a tree, is walked once per path.
		if slices.Contains(seen, typ) {
			return
		}
		seen = append(seen, typ)
		for field := range typ.Fields() {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.Anonymous && name == "" {
				walk(field.Type, prefix, seen)
				continue
			}
			if name == "-" || !field.IsExported() {
				continue
			}
			if name == "" {
				name = field.Name
			}
			path := name
			if prefix != "" {
				path = prefix + "." + name
			}
			paths = append(paths, path)
			walk(field.Type, path, seen)
		}
	}
	walk(typ, "", nil)
	slices.Sort(paths)
	return slices.Compact(paths)
}

// Each kind the engine serves has a version and a recorded shape, and its
// body writes every key that version recorded. A key removed or renamed
// needs the kind's version raised, since a reader of that version would miss
// it; a key added only needs recording (go test -run
// TestEveryDocumentKeepsItsVersionsKeys -update), which never drops one.
func TestEveryDocumentKeepsItsVersionsKeys(t *testing.T) {
	t.Parallel()
	if !slices.Equal(slices.Sorted(maps.Keys(documentTypes)), slices.Sorted(maps.Keys(documentVersions))) {
		t.Fatalf("the kinds with a view type %v are not the kinds served %v", slices.Sorted(maps.Keys(documentTypes)), slices.Sorted(maps.Keys(documentVersions)))
	}
	for kind, typ := range documentTypes {
		version, _ := DocumentVersion(kind)
		file := filepath.Join("testdata", "documents", fmt.Sprintf("%s.v%d.keys", kind, version))
		current := keyPaths(typ)
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) && *updateShapes {
			data = nil
		} else if err != nil {
			t.Fatalf("the %s document has no recorded shape for version %d (%v): record it with -update", kind, version, err)
		}
		recorded := strings.Fields(string(data))
		var removed, added []string
		for _, key := range recorded {
			if !slices.Contains(current, key) {
				removed = append(removed, key)
			}
		}
		for _, key := range current {
			if !slices.Contains(recorded, key) {
				added = append(added, key)
			}
		}
		if len(removed) > 0 {
			t.Errorf("the %s document no longer writes %v, which version %d has: raise its version in documentVersions and record the new version's keys with -update", kind, removed, version)
			continue
		}
		if len(added) == 0 {
			continue
		}
		if !*updateShapes {
			t.Errorf("the %s document writes keys version %d has not recorded: %v; record them with -update", kind, version, added)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(strings.Join(current, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// documentAs reads a document's body as the view type it was written from,
// after checking it is a document of kind at its version.
func documentAs[T any](t *testing.T, kind DocumentKind) func(Document, error) T {
	return func(document Document, err error) T {
		t.Helper()
		if err != nil {
			t.Fatalf("the %s document: %v", kind, err)
		}
		version, _ := DocumentVersion(kind)
		if document.SchemaVersion != SchemaVersion || document.Kind != kind || document.Version != version {
			t.Fatalf("the %s document is %+v", kind, document)
		}
		var view T
		if err := json.Unmarshal(document.Body, &view); err != nil {
			t.Fatalf("the %s document's body: %v", kind, err)
		}
		return view
	}
}

// The run detail's and the inbox's screens are documents on *Local: each
// reads the run as the service shows it, a run the engine does not have is
// not found, and a request that has ended reads nothing.
func TestTheRunScreensAreDocumentsOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	paused := reviewing(t, offline, local, "Add a flag")
	ctx := context.Background()
	run := RunID(paused.ID)

	if view := documentAs[app.WorkflowRunView](t, DocumentRun)(local.RunView(ctx, run)); view.ID != paused.ID || len(view.Steps) == 0 {
		t.Fatalf("the run document = %+v", view)
	}
	if runs := documentAs[[]app.WorkflowRunView](t, DocumentRuns)(local.RunsView(ctx)); !slices.ContainsFunc(runs, func(view app.WorkflowRunView) bool { return view.ID == paused.ID }) {
		t.Fatalf("the runs document = %+v, want run %s", runs, paused.ID)
	}
	if task := documentAs[domain.TaskSpec](t, DocumentRunTask)(local.RunTaskView(ctx, run)); task.Objective != "Add a flag" {
		t.Fatalf("the run's task = %+v", task)
	}
	if rounds := documentAs[[]app.RoundView](t, DocumentRounds)(local.RoundsView(ctx, run)); len(rounds) != 1 {
		t.Fatalf("the rounds = %+v", rounds)
	}
	if review := documentAs[app.ReviewView](t, DocumentReview)(local.ReviewView(ctx, run)); review.Round != 1 {
		t.Fatalf("the review = %+v", review)
	}
	documentAs[app.ResumeView](t, DocumentResume)(local.ResumeView(ctx, run))
	documentAs[app.RunFailureView](t, DocumentFailure)(local.FailureView(ctx, run))
	documentAs[app.StepContextView](t, DocumentStepContext)(local.StepContextView(ctx, run, "implement"))
	documentAs[[]app.GateStep](t, DocumentGateArtifacts)(local.GateArtifactsView(ctx, run, "approval"))
	artifacts := documentAs[[]app.ArtifactView](t, DocumentArtifacts)(local.ArtifactsView(ctx, run))
	if len(artifacts) == 0 {
		t.Fatal("a reviewing run has artifacts")
	}
	if artifact := documentAs[app.ArtifactView](t, DocumentArtifact)(local.ArtifactView(ctx, artifacts[0].Digest)); artifact.Digest != artifacts[0].Digest {
		t.Fatalf("the artifact = %+v, want %s", artifact, artifacts[0].Digest)
	}
	documentAs[[]app.RunTaskView](t, DocumentMessages)(local.MessagesView(ctx, run))
	threads := documentAs[[]app.ThreadView](t, DocumentThreads)(local.ThreadsView(ctx))
	if len(threads) == 0 {
		t.Fatal("a reviewing run asks a person")
	}
	if thread := documentAs[app.ThreadDetailView](t, DocumentThread)(local.ThreadView(ctx, threads[0].TaskID)); thread.TaskID != threads[0].TaskID {
		t.Fatalf("the thread = %+v, want %s", thread, threads[0].TaskID)
	}

	if _, err := local.RunView(ctx, "run-never"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the document of a run that never was = %v, want ErrNotFound", err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := local.RunsView(ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the runs under an ended request = %v, want context.Canceled", err)
	}
}

// A plan's approval screen is a document read from what the engine keeps
// with the plan, at the plan's latest version.
func TestThePlanScreenIsADocumentOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:screen", Project: ProjectID(offline.ProjectID), Task: &TaskRequest{Objective: "Add a flag"}})
	if err != nil {
		t.Fatal(err)
	}
	screen := documentAs[app.WorkflowPlanView](t, DocumentPlanScreen)(local.PlanView(ctx, plan.ID))
	if screen.Workflow.ID != string(plan.ID) || screen.Project.ID != offline.ProjectID || screen.Task.Objective != "Add a flag" || len(screen.Candidates) == 0 {
		t.Fatalf("the plan screen = %+v", screen)
	}
	revised, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:screen-revise", Plan: plan.ID, Digest: plan.Digest, Document: staffed(t, plan.Document, "security", "reviewer")})
	if err != nil {
		t.Fatal(err)
	}
	screen = documentAs[app.WorkflowPlanView](t, DocumentPlanScreen)(local.PlanView(ctx, revised.ID))
	if step := screen.Workflow.Steps[1]; step.ID != "security" || step.Agent != "reviewer" {
		t.Fatalf("the plan screen after a revision shows %+v, want the revised staffing", step)
	}
	if _, err := local.PlanView(ctx, "plan-never"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the screen of a plan that never was = %v, want ErrNotFound", err)
	}
}

// A rerun's approval screen, what an edit of it would do, and its rule
// edits are documents on *Local, each of the rerun plan of the run named.
func TestTheRerunScreensAreDocumentsOnLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	run := stopped(t, offline, local, "screens")
	plan, err := local.Plan(ctx, PlanRequest{OperationID: "cli:screens-rerun", From: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	screen := documentAs[app.RerunView](t, DocumentRerun)(local.RerunView(ctx, run.ID, plan.ID))
	if screen.RunID != string(run.ID) || len(screen.Plan.Workflow.Steps) == 0 || !screen.Resume.Stopped {
		t.Fatalf("the rerun screen = %+v", screen)
	}
	if _, err := local.RerunView(ctx, "run-other", plan.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the rerun screen of another run's plan = %v, want ErrNotFound", err)
	}

	edited := staffed(t, plan.Document, "security", "reviewer")
	revised, err := local.Revise(ctx, ReviseRequest{OperationID: "cli:screens-revise", Plan: plan.ID, Digest: plan.Digest, Document: edited})
	if err != nil {
		t.Fatal(err)
	}
	document, err := plandoc.Decode(edited)
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := json.Marshal(document.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	outlook := documentAs[app.RerunRevision](t, DocumentRerunOutlook)(local.RerunOutlook(ctx, run.ID, revised.ID, workflow))
	if !slices.Contains(outlook.Edited, "security") || outlook.Workflow.Steps[1].Agent != "reviewer" {
		t.Fatalf("the rerun outlook = %+v, want the security stage edited", outlook)
	}
	for name, edit := range map[string]string{"not JSON": "not a workflow", "empty": "{}", "null": "null", "no steps": `{"steps":[]}`, "steps out of order": reordered(t, workflow)} {
		if _, err := local.RerunOutlook(ctx, run.ID, revised.ID, json.RawMessage(edit)); !isRefusal(err, RefusalInvalid) {
			t.Fatalf("an outlook of an edit %s = %v, want refused as invalid", name, err)
		}
	}
	documentAs[app.RuleEditsView](t, DocumentRuleEdits)(local.RerunRuleEdits(ctx, run.ID, workflow))
}

// reordered is workflow with its first two steps swapped.
func reordered(t *testing.T, workflow json.RawMessage) string {
	t.Helper()
	var spec domain.WorkflowSpec
	if err := json.Unmarshal(workflow, &spec); err != nil {
		t.Fatal(err)
	}
	spec.Steps[0], spec.Steps[1] = spec.Steps[1], spec.Steps[0]
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func isRefusal(err error, code RefusalCode) bool {
	refusal, ok := errors.AsType[*Refusal](err)
	return ok && refusal.Code == code
}

// A document of a kind the engine does not serve is not made.
func TestNoDocumentIsMadeOfAnUnknownKind(t *testing.T) {
	t.Parallel()
	if _, err := newDocument("no-such-kind", struct{}{}); err == nil {
		t.Fatal("a document of an unknown kind was made")
	}
	if _, ok := DocumentVersion("no-such-kind"); ok {
		t.Fatal("an unknown kind has a version")
	}
}
