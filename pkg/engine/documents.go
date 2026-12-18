package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
)

// The screens the desktop reads, as versioned view documents
// (docs/adr/015-view-documents.md). Each read returns a Document whose body
// is the screen's JSON, key for key as the view reads it. Its fields are
// Inkuna's own and not promised one by one, as a plan's document is not; a
// reader follows the kind's Version instead. The documents are on *Local:
// each screen is this machine's runs, plans, and inbox.

// Document is a screen's read, or an editor's content, as JSON.
type Document struct {
	SchemaVersion int `json:"schemaVersion"`
	// Kind says what the body is, such as "run" or "planScreen".
	Kind DocumentKind `json:"kind"`
	// Version is the body's shape, per kind. It goes up when a field is
	// removed, renamed, or changes meaning, and stays when a field is added.
	Version int             `json:"version"`
	Body    json.RawMessage `json:"body"`
}

// DocumentKind names what a Document's body is.
type DocumentKind string

// The kinds of document, each with its body's version in documentVersions.
const (
	// DocumentRun is a run as the run detail shows it: its plan, each
	// step's state, events, and outputs, its worktree and pull request.
	DocumentRun DocumentKind = "run"
	// DocumentRuns is the runs the Tasks screen lists: live runs first,
	// then the history.
	DocumentRuns DocumentKind = "runs"
	// DocumentRunTask is the task a run carries out.
	DocumentRunTask DocumentKind = "runTask"
	// DocumentStepContext is what one step of a run was given: its context
	// envelope and the handoff it received.
	DocumentStepContext DocumentKind = "stepContext"
	// DocumentArtifacts is the artifacts a run's steps produced.
	DocumentArtifacts DocumentKind = "artifacts"
	// DocumentArtifact is one artifact with its content.
	DocumentArtifact DocumentKind = "artifact"
	// DocumentGateArtifacts is what a gate asks a person to review: each
	// step before it and the artifacts it produced.
	DocumentGateArtifacts DocumentKind = "gateArtifacts"
	// DocumentRounds is a run's rounds: each time it ran, and why.
	DocumentRounds DocumentKind = "rounds"
	// DocumentFailure is why a run failed and what can be done about it.
	DocumentFailure DocumentKind = "failure"
	// DocumentReview is a run's review: its findings and their state.
	DocumentReview DocumentKind = "review"
	// DocumentResume is what resuming a stopped run would do, or why it
	// cannot.
	DocumentResume DocumentKind = "resume"
	// DocumentMessages is the A2A tasks and messages of a run's agents.
	DocumentMessages DocumentKind = "messages"
	// DocumentThreads is the inbox: what agents asked people.
	DocumentThreads DocumentKind = "threads"
	// DocumentThread is one of the inbox's threads with its messages.
	DocumentThread DocumentKind = "thread"
	// DocumentPlanScreen is a plan's approval screen: the plan with its
	// project and task, what planning decided, noted, and spent, and the
	// agents and MCP servers a step may take.
	DocumentPlanScreen DocumentKind = "planScreen"
	// DocumentRerun is a rerun's approval screen: its plan screen and what
	// resuming under the plan would do.
	DocumentRerun DocumentKind = "rerun"
	// DocumentRerunOutlook is a rerun's plan as Go rebuilt it for an edit,
	// the steps edited, and what resuming under it would do.
	DocumentRerunOutlook DocumentKind = "rerunOutlook"
	// DocumentRuleEdits is a rerun's access changes made to the rule its
	// run was planned from, for the Rules editor.
	DocumentRuleEdits DocumentKind = "ruleEdits"
	// DocumentConfiguration is inkuna.yaml as the settings form edits it,
	// with the status of every declared secret and never a value.
	DocumentConfiguration DocumentKind = "configuration"
	// DocumentRuntimes is every runtime: the built-ins and those inkuna.yaml
	// declares.
	DocumentRuntimes DocumentKind = "runtimes"
	// DocumentRunUsage is each model call a run made, with its usage and
	// cost.
	DocumentRunUsage DocumentKind = "runUsage"
	// DocumentTaskCost is what a task cost, by run, agent, runtime, model,
	// and stage.
	DocumentTaskCost DocumentKind = "taskCost"
	// DocumentPeriodCost is what each task cost over a period, and their sum.
	DocumentPeriodCost DocumentKind = "periodCost"
	// DocumentLinearIssue is a Linear issue read to plan a task from.
	DocumentLinearIssue DocumentKind = "linearIssue"
	// DocumentStoryDone is what marking a run's story done changed.
	DocumentStoryDone DocumentKind = "storyDone"
	// DocumentTrackerChange is one of a run's tracker changes, after it was
	// tried again.
	DocumentTrackerChange DocumentKind = "trackerChange"
	// DocumentAgents is the agents available to a project.
	DocumentAgents DocumentKind = "agents"
	// DocumentAgentDefinition is one agent's definition, as its Markdown
	// file holds it.
	DocumentAgentDefinition DocumentKind = "agentDefinition"
	// DocumentAgent is one agent, with where it is defined.
	DocumentAgent DocumentKind = "agent"
	// DocumentRemoteAgents is every connected remote agent.
	DocumentRemoteAgents DocumentKind = "remoteAgents"
	// DocumentRemoteAgentPreview is an Agent Card fetched for review.
	DocumentRemoteAgentPreview DocumentKind = "remoteAgentPreview"
	// DocumentCatalog is what the catalog offers to add.
	DocumentCatalog DocumentKind = "catalog"
	// DocumentCatalogResult is what adding a catalog item did, or would do.
	DocumentCatalogResult DocumentKind = "catalogResult"
	// DocumentRules is a project's rules as the Rules editor edits them.
	DocumentRules DocumentKind = "rules"
	// DocumentStageLibrary is the shared stages and groups rules can use.
	DocumentStageLibrary DocumentKind = "stageLibrary"
	// DocumentRulesCheck is where the first mistake in edited rules is.
	DocumentRulesCheck DocumentKind = "rulesCheck"
	// DocumentRulesDocument is rules as a document, read from YAML or with
	// every use expanded.
	DocumentRulesDocument DocumentKind = "rulesDocument"
	// DocumentDocGraph is how docs link to each other and to other projects.
	DocumentDocGraph DocumentKind = "docGraph"
	// DocumentDashboard is the Dashboard.
	DocumentDashboard DocumentKind = "dashboard"
)

// documentVersions is each kind's body version. A kind without one is not
// served.
var documentVersions = map[DocumentKind]int{
	DocumentRun: 1, DocumentRuns: 1, DocumentRunTask: 1, DocumentStepContext: 1, DocumentArtifacts: 1, DocumentArtifact: 1,
	DocumentGateArtifacts: 1, DocumentRounds: 1, DocumentFailure: 1, DocumentReview: 1, DocumentResume: 1, DocumentMessages: 1,
	DocumentThreads: 1, DocumentThread: 1, DocumentPlanScreen: 1, DocumentRerun: 1, DocumentRerunOutlook: 1, DocumentRuleEdits: 1,
	DocumentConfiguration: 1, DocumentRuntimes: 1, DocumentRunUsage: 1, DocumentTaskCost: 1, DocumentPeriodCost: 1,
	DocumentLinearIssue: 1, DocumentStoryDone: 1, DocumentTrackerChange: 1,
	DocumentAgents: 1, DocumentAgentDefinition: 1, DocumentAgent: 1, DocumentRemoteAgents: 1, DocumentRemoteAgentPreview: 1,
	DocumentCatalog: 1, DocumentCatalogResult: 1, DocumentRules: 1, DocumentStageLibrary: 1, DocumentRulesCheck: 1,
	DocumentRulesDocument: 1, DocumentDocGraph: 1, DocumentDashboard: 1,
}

// DocumentVersion is the body version the engine writes for kind, and false
// for a kind it does not serve.
func DocumentVersion(kind DocumentKind) (int, bool) {
	version, ok := documentVersions[kind]
	return version, ok
}

// newDocument wraps view as a document of kind.
func newDocument(kind DocumentKind, view any) (Document, error) {
	version, ok := documentVersions[kind]
	if !ok {
		return Document{}, fmt.Errorf("no document kind %q", kind)
	}
	body, err := json.Marshal(view)
	if err != nil {
		return Document{}, fmt.Errorf("encode the %s document: %w", kind, err)
	}
	return Document{SchemaVersion: SchemaVersion, Kind: kind, Version: version, Body: body}, nil
}

// document reads a screen from the service under an in-flight slot, unless
// ctx has already ended, and wraps it as a document of kind.
func (local *Local) document(ctx context.Context, kind DocumentKind, read func(*app.Service) (any, error)) (Document, error) {
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	service, release, err := local.service()
	if err != nil {
		return Document{}, err
	}
	defer release()
	view, err := read(service)
	if err != nil {
		return Document{}, publicError(err)
	}
	return newDocument(kind, view)
}

// RunView reads a run as the run detail shows it, or ErrNotFound.
func (local *Local) RunView(ctx context.Context, run RunID) (Document, error) {
	if _, err := local.Run(ctx, run); err != nil {
		return Document{}, err
	}
	return local.document(ctx, DocumentRun, func(service *app.Service) (any, error) {
		return app.WorkflowRunOf(service, string(run))
	})
}

// RunsView reads the runs the Tasks screen lists.
func (local *Local) RunsView(ctx context.Context) (Document, error) {
	return local.document(ctx, DocumentRuns, func(service *app.Service) (any, error) {
		return app.WorkflowRunsOf(service)
	})
}

// RunTaskView reads the task a run carries out.
func (local *Local) RunTaskView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentRunTask, func(service *app.Service) (any, error) {
		return app.RunTaskOf(service, string(run))
	})
}

// StepContextView reads what one step of a run was given.
func (local *Local) StepContextView(ctx context.Context, run RunID, step string) (Document, error) {
	return local.document(ctx, DocumentStepContext, func(service *app.Service) (any, error) {
		return app.RunContextOf(service, string(run), step)
	})
}

// ArtifactsView reads the artifacts a run's steps produced.
func (local *Local) ArtifactsView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentArtifacts, func(service *app.Service) (any, error) {
		return app.RunArtifactsOf(service, string(run))
	})
}

// ArtifactView reads one artifact, by its digest, with its content.
func (local *Local) ArtifactView(ctx context.Context, digest string) (Document, error) {
	return local.document(ctx, DocumentArtifact, func(service *app.Service) (any, error) {
		return app.ReadArtifactOf(service, digest)
	})
}

// GateArtifactsView reads what one of a run's gates asks a person to
// review.
func (local *Local) GateArtifactsView(ctx context.Context, run RunID, gate string) (Document, error) {
	return local.document(ctx, DocumentGateArtifacts, func(service *app.Service) (any, error) {
		return app.GateArtifactsOf(service, string(run), gate)
	})
}

// RoundsView reads a run's rounds.
func (local *Local) RoundsView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentRounds, func(service *app.Service) (any, error) {
		return app.RunRoundsOf(service, string(run))
	})
}

// FailureView reads why a run failed.
func (local *Local) FailureView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentFailure, func(service *app.Service) (any, error) {
		return app.RunFailureOf(service, string(run))
	})
}

// ReviewView reads a run's review.
func (local *Local) ReviewView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentReview, func(service *app.Service) (any, error) {
		return app.RunReviewOf(service, string(run))
	})
}

// ResumeView reads what resuming a stopped run would do.
func (local *Local) ResumeView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentResume, func(service *app.Service) (any, error) {
		return app.RunResumeOf(service, string(run))
	})
}

// MessagesView reads the A2A tasks and messages of a run's agents.
func (local *Local) MessagesView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentMessages, func(service *app.Service) (any, error) {
		return app.RunMessagesOf(service, string(run))
	})
}

// ThreadsView reads the inbox.
func (local *Local) ThreadsView(ctx context.Context) (Document, error) {
	return local.document(ctx, DocumentThreads, func(service *app.Service) (any, error) {
		return app.ThreadsOf(service)
	})
}

// ThreadView reads one of the inbox's threads, by its A2A task's ID.
func (local *Local) ThreadView(ctx context.Context, task string) (Document, error) {
	return local.document(ctx, DocumentThread, func(service *app.Service) (any, error) {
		return app.ThreadOf(service, task)
	})
}

// PlanView reads a plan's approval screen from what the engine keeps with
// the plan. A rerun's plan has its own screen (RerunView).
func (local *Local) PlanView(ctx context.Context, plan PlanID) (Document, error) {
	return local.document(ctx, DocumentPlanScreen, func(service *app.Service) (any, error) {
		return app.PlanScreenOf(ctx, service, string(plan))
	})
}

// RerunView reads the approval screen of plan, a rerun plan of run: the plan
// at its latest version and what resuming under it would do.
func (local *Local) RerunView(ctx context.Context, run RunID, plan PlanID) (Document, error) {
	return local.document(ctx, DocumentRerun, func(service *app.Service) (any, error) {
		workflow, err := local.rerunPlan(ctx, run, plan)
		if err != nil {
			return nil, err
		}
		return app.RerunScreen(ctx, service, string(run), workflow)
	})
}

// RerunOutlook reads what a rerun of run under plan, a rerun plan the
// person edited, would do: the plan as Go rebuilt it, the steps edited, and
// what resuming would keep. edited is the workflow the person sent, as the
// approval screen's JSON, which Revise has stored as plan's latest version.
func (local *Local) RerunOutlook(ctx context.Context, run RunID, plan PlanID, edited json.RawMessage) (Document, error) {
	var sent domain.WorkflowSpec
	if err := json.Unmarshal(edited, &sent); err != nil {
		return Document{}, &Refusal{Code: RefusalInvalid, Reason: "the edited plan is not a workflow: " + err.Error()}
	}
	return local.document(ctx, DocumentRerunOutlook, func(service *app.Service) (any, error) {
		revised, err := local.rerunPlan(ctx, run, plan)
		if err != nil {
			return nil, err
		}
		return app.RerunOutlook(ctx, service, string(run), sent, revised)
	})
}

// RerunRuleEdits makes a rerun's access changes, in edited, the workflow
// the person sent as the approval screen's JSON, to the rule run was planned
// from, for the person to review and save in the Rules editor.
func (local *Local) RerunRuleEdits(ctx context.Context, run RunID, edited json.RawMessage) (Document, error) {
	var sent domain.WorkflowSpec
	if err := json.Unmarshal(edited, &sent); err != nil {
		return Document{}, &Refusal{Code: RefusalInvalid, Reason: "the edited plan is not a workflow: " + err.Error()}
	}
	return local.document(ctx, DocumentRuleEdits, func(service *app.Service) (any, error) {
		return app.RerunRuleEditsOf(ctx, service, string(run), sent)
	})
}

// rerunPlan reads the workflow of plan, at its latest version, if it is a
// rerun plan of run.
func (local *Local) rerunPlan(ctx context.Context, run RunID, plan PlanID) (domain.WorkflowSpec, error) {
	store, err := local.store()
	if err != nil {
		return domain.WorkflowSpec{}, err
	}
	stored, err := store.RerunPlan(ctx, string(plan))
	if err != nil {
		return domain.WorkflowSpec{}, notFound(err, "rerun plan "+string(plan))
	}
	if stored.Run != string(run) {
		return domain.WorkflowSpec{}, fmt.Errorf("%w: rerun plan %s of run %s", ErrNotFound, plan, run)
	}
	return stored.Spec, nil
}
