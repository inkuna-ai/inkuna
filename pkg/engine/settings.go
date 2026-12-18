package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Settings, cost, and the tracker-shaped writes, as view documents
// (docs/adr/015-view-documents.md): inkuna.yaml as the settings form edits
// it, the runtimes, what runs and tasks cost, and the results of importing
// a Linear issue, marking a story done, and retrying a tracker change. A
// change is refused once its request has ended, and once it starts it
// completes, so inkuna.yaml and the keychain never disagree halfway. No
// document carries a secret's value: the configuration's carries each
// secret's status.

// FieldError is a problem with one field of inkuna.yaml.
type FieldError struct {
	// Field is the field's path, such as "runtimes.claude.command".
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ConfigurationView reads inkuna.yaml as the settings form shows it, with
// the status of every declared secret.
func (local *Local) ConfigurationView(ctx context.Context) (Document, error) {
	return local.document(ctx, DocumentConfiguration, func(service *app.Service) (any, error) {
		return app.ConfigurationOf(ctx, service)
	})
}

// ValidateConfiguration says every problem SaveConfiguration would refuse
// file for, by field, and saves nothing. file is the configuration
// document's file, as the settings form sends it.
func (local *Local) ValidateConfiguration(ctx context.Context, file []byte) ([]FieldError, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	problems, err := app.ValidateConfigurationOf(ctx, service, string(file))
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]FieldError, 0, len(problems))
	for _, problem := range problems {
		public = append(public, FieldError{Field: problem.Field, Message: problem.Message})
	}
	return public, nil
}

// SaveConfiguration checks and writes file as inkuna.yaml, then reads the
// configuration as the settings form shows it next.
func (local *Local) SaveConfiguration(ctx context.Context, file []byte) (Document, error) {
	return local.document(ctx, DocumentConfiguration, func(service *app.Service) (any, error) {
		return app.SaveConfigurationOf(ctx, service, string(file))
	})
}

// RuntimesView reads every runtime: the built-ins and those inkuna.yaml
// declares.
func (local *Local) RuntimesView(ctx context.Context) (Document, error) {
	return local.document(ctx, DocumentRuntimes, func(service *app.Service) (any, error) {
		return app.RuntimesOf(ctx, service)
	})
}

// SaveRuntime writes runtime, a runtime's entry as the runtimes document
// shows it, to inkuna.yaml under name, and reads the runtimes next.
func (local *Local) SaveRuntime(ctx context.Context, name string, runtime []byte) (Document, error) {
	return local.document(ctx, DocumentRuntimes, func(service *app.Service) (any, error) {
		return app.SaveRuntimeOf(ctx, service, name, string(runtime))
	})
}

// DeleteRuntime removes a runtime's entry from inkuna.yaml, which resets a
// built-in, and reads the runtimes next.
func (local *Local) DeleteRuntime(ctx context.Context, name string) (Document, error) {
	return local.document(ctx, DocumentRuntimes, func(service *app.Service) (any, error) {
		return app.DeleteRuntimeOf(ctx, service, name)
	})
}

// RunUsageView reads each model call a run made, with its usage and cost.
func (local *Local) RunUsageView(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentRunUsage, func(service *app.Service) (any, error) {
		return app.RunUsageOf(ctx, service, string(run))
	})
}

// TaskCostView reads what a task cost, by run, agent, runtime, model, and
// stage.
func (local *Local) TaskCostView(ctx context.Context, task TaskID) (Document, error) {
	return local.document(ctx, DocumentTaskCost, func(service *app.Service) (any, error) {
		return app.TaskCostOf(ctx, service, string(task))
	})
}

// PeriodCostView reads what each task cost over a period, the most
// expensive first, and their sum: project's tasks, or every project's when
// project is empty. from and to are RFC 3339 times; a call counts in the
// period it ended in, from included and to not, and an empty bound leaves
// that side open.
func (local *Local) PeriodCostView(ctx context.Context, project ProjectID, from, to string) (Document, error) {
	return local.document(ctx, DocumentPeriodCost, func(service *app.Service) (any, error) {
		return app.TaskCostsOf(ctx, service, string(project), from, to)
	})
}

// ImportLinearIssue reads a Linear issue, by its identifier or URL, to plan
// a task from.
func (local *Local) ImportLinearIssue(ctx context.Context, reference string) (Document, error) {
	return local.document(ctx, DocumentLinearIssue, func(service *app.Service) (any, error) {
		return app.ImportLinearIssueOf(ctx, service, reference)
	})
}

// MarkStoryDone attaches a run's merged pull request to its story and moves
// the story to Done, as far as the repository's tracker settings allow.
func (local *Local) MarkStoryDone(ctx context.Context, run RunID) (Document, error) {
	return local.document(ctx, DocumentStoryDone, func(service *app.Service) (any, error) {
		return app.MarkStoryDoneOf(ctx, service, string(run))
	})
}

// RetryTrackerChange tries one of a run's failed tracker changes again.
func (local *Local) RetryTrackerChange(ctx context.Context, run RunID, change string) (Document, error) {
	return local.document(ctx, DocumentTrackerChange, func(service *app.Service) (any, error) {
		return app.RetryTrackerChangeOf(ctx, service, string(run), change)
	})
}

// CommentTarget is the stage a new comment on a line of a run's change goes
// to unless the person picks another: the stage whose commit last changed
// path's line on side, "old" or "new", when changes can be sent to it, and
// otherwise the stage the review bar starts on.
func (local *Local) CommentTarget(ctx context.Context, run RunID, path, side string, line int) (string, error) {
	service, release, err := local.service()
	if err != nil {
		return "", err
	}
	defer release()
	stage, err := app.CommentTargetOf(ctx, service, string(run), path, side, line)
	return stage, publicError(err)
}
