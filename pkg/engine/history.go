package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Deleting history and cleaning up what runs left on disk. They are on
// *Local: deleting history belongs to the engine's owner, and worktrees are
// this machine's (docs/adr/010-engine-public-types.md). Deleting history
// takes only finished tasks and runs, and never touches a tracker or the
// remote.

// TaskDeletePreview is what deleting a task, or one of its runs, would
// remove, shown before it is done.
type TaskDeletePreview struct {
	TaskID    string `json:"taskId"`
	ProjectID string `json:"projectId"`
	Title     string `json:"title"`
	// Refused says why the task cannot be deleted now; empty when it can.
	Refused string             `json:"refused,omitempty"`
	Runs    []RunDeletePreview `json:"runs"`
}

// RunDeletePreview is one run a delete would remove.
type RunDeletePreview struct {
	RunID      string `json:"runId"`
	Title      string `json:"title"`
	State      string `json:"state"`
	FinishedAt string `json:"finishedAt,omitempty"`
	// Worktree is the run's worktree while it is there; one another run of
	// the task shares is listed on the first.
	Worktree *WorktreePreview `json:"worktree,omitempty"`
	// Branch is the branch the run committed to while it exists, listed on
	// the first run of the task that used it.
	Branch *BranchPreview `json:"branch,omitempty"`
}

// WorktreePreview is a worktree a delete may remove.
type WorktreePreview struct {
	Path string `json:"path"`
	// Bytes is the size of the files in it.
	Bytes     int64  `json:"bytes"`
	Removable bool   `json:"removable"`
	Reason    string `json:"reason,omitempty"`
}

// BranchPreview is a branch a delete may remove, once the person confirms
// it at Commit; Unique is how many commits only it has.
type BranchPreview struct {
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	Commit    string `json:"commit"`
	Unique    int    `json:"unique"`
	Deletable bool   `json:"deletable"`
	Reason    string `json:"reason,omitempty"`
}

// DeleteOptions says what a delete removes beside the history.
type DeleteOptions struct {
	// RemoveWorktrees removes each deleted run's worktree that has no
	// uncommitted changes. One that has them is kept.
	RemoveWorktrees bool `json:"removeWorktrees"`
	// DeleteBranches names the branches to delete, by project and then
	// branch, each with the commit the person confirmed it at after a
	// preview. A branch it does not name is kept, and so is one that moved
	// since.
	DeleteBranches map[string]map[string]string `json:"deleteBranches,omitempty"`
}

// DeleteReport is what a delete removed and kept, task by task.
type DeleteReport struct {
	Tasks []TaskDeleteReport `json:"tasks"`
}

// TaskDeleteReport is what deleting one task, or one run of it, removed.
type TaskDeleteReport struct {
	TaskID string `json:"taskId"`
	// RunID is set when only this one run of the task was deleted.
	RunID string      `json:"runId,omitempty"`
	Rows  []TableRows `json:"rows"`
	// Blobs and BlobBytes count the artifacts freed; KeptBlobs those
	// another task still uses, which stay.
	Blobs     int               `json:"blobs"`
	BlobBytes int64             `json:"blobBytes"`
	KeptBlobs int               `json:"keptBlobs"`
	Worktrees []WorktreeOutcome `json:"worktrees"`
	Branches  []BranchOutcome   `json:"branches"`
	// Links are the tracker issues the task was linked to. Only Inkuna's
	// link is gone; nothing changed in the tracker.
	Links []DroppedLink `json:"links"`
	// Problems are what went wrong after the task's rows were deleted.
	Problems []string `json:"problems,omitempty"`
}

// TableRows is how many rows a delete removed from one table.
type TableRows struct {
	Table string `json:"table"`
	Rows  int64  `json:"rows"`
}

// WorktreeOutcome is what a delete did with a run's worktree.
type WorktreeOutcome struct {
	RunID   string `json:"runId"`
	Path    string `json:"path"`
	Removed bool   `json:"removed"`
	// Reason says why it was kept.
	Reason string `json:"reason,omitempty"`
}

// BranchOutcome is what a delete did with a run's branch.
type BranchOutcome struct {
	RunID   string `json:"runId"`
	Name    string `json:"name"`
	Commit  string `json:"commit,omitempty"`
	Unique  int    `json:"unique"`
	Deleted bool   `json:"deleted"`
	// Reason says why it was kept.
	Reason string `json:"reason,omitempty"`
}

// DroppedLink is a tracker issue a deleted task was linked to.
type DroppedLink struct {
	Tracker string `json:"tracker"`
	ID      string `json:"id"`
	URL     string `json:"url,omitempty"`
}

// StorageUsage is what Inkuna keeps on disk.
type StorageUsage struct {
	// Artifacts and ArtifactBytes count the blobs in the artifact store.
	Artifacts     int   `json:"artifacts"`
	ArtifactBytes int64 `json:"artifactBytes"`
	// Worktrees and WorktreeBytes count the worktrees Inkuna made that are
	// still on disk: those a run records, and those a delete kept.
	Worktrees     int   `json:"worktrees"`
	WorktreeBytes int64 `json:"worktreeBytes"`
	// Kept are the worktrees a delete left on disk, the most recent first.
	Kept []KeptWorktree `json:"kept"`
	// Problems are what could not be read; the rest is still counted.
	Problems []string `json:"problems,omitempty"`
}

// KeptWorktree is a worktree a delete left on disk, and why.
type KeptWorktree struct {
	Path        string `json:"path"`
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName,omitempty"`
	Branch      string `json:"branch,omitempty"`
	// TaskID, RunID, and Title name the deleted run that made it.
	TaskID string `json:"taskId"`
	RunID  string `json:"runId"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
	KeptAt string `json:"keptAt"`
	Bytes  int64  `json:"bytes"`
}

// PreviewDeleteTasks says what deleting each task would remove, or why it
// cannot be deleted now.
func (local *Local) PreviewDeleteTasks(ctx context.Context, tasks []TaskID) ([]TaskDeletePreview, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	previews, err := app.PreviewDeleteTasksOf(ctx, service, taskIDs(tasks))
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]TaskDeletePreview, 0, len(previews))
	for _, preview := range previews {
		public = append(public, taskDeletePreviewOf(preview))
	}
	return public, nil
}

// PreviewDeleteRun says what deleting one run would remove, or why it
// cannot be deleted now.
func (local *Local) PreviewDeleteRun(ctx context.Context, run RunID) (TaskDeletePreview, error) {
	service, release, err := local.service()
	if err != nil {
		return TaskDeletePreview{}, err
	}
	defer release()
	preview, err := app.PreviewDeleteRunOf(ctx, service, string(run))
	if err != nil {
		return TaskDeletePreview{}, publicError(err)
	}
	return taskDeletePreviewOf(preview), nil
}

// DeleteTasks deletes finished tasks with their runs, and, as options say,
// their worktrees and confirmed branches. A task with a run still active is
// refused, and nothing is deleted.
func (local *Local) DeleteTasks(ctx context.Context, tasks []TaskID, options DeleteOptions) (DeleteReport, error) {
	service, release, err := local.service()
	if err != nil {
		return DeleteReport{}, err
	}
	defer release()
	report, err := app.DeleteTasksOf(ctx, service, taskIDs(tasks), deleteOptionsOf(options))
	if err != nil {
		return DeleteReport{}, publicError(err)
	}
	return deleteReportOf(report), nil
}

// DeleteRun deletes one finished run, and leaves its task and other runs.
func (local *Local) DeleteRun(ctx context.Context, run RunID, options DeleteOptions) (DeleteReport, error) {
	service, release, err := local.service()
	if err != nil {
		return DeleteReport{}, err
	}
	defer release()
	report, err := app.DeleteRunOf(ctx, service, string(run), deleteOptionsOf(options))
	if err != nil {
		return DeleteReport{}, publicError(err)
	}
	return deleteReportOf(report), nil
}

// RemoveRunWorktree removes a finished run's worktree, if it has no
// uncommitted changes, and returns the run as it is now. The branch stays.
func (local *Local) RemoveRunWorktree(ctx context.Context, run RunID) (Run, error) {
	service, release, err := local.service()
	if err != nil {
		return Run{}, err
	}
	defer release()
	if _, err := app.RemoveRunWorktreeOf(ctx, service, string(run)); err != nil {
		return Run{}, publicError(err)
	}
	store, err := local.store()
	if err != nil {
		return Run{}, err
	}
	return readRun(ctx, store, string(run))
}

// StorageUsage says what Inkuna keeps on disk: its artifacts, and the
// worktrees its runs made that are still there.
func (local *Local) StorageUsage(ctx context.Context) (StorageUsage, error) {
	service, release, err := local.service()
	if err != nil {
		return StorageUsage{}, err
	}
	defer release()
	usage, err := app.StorageUsageOf(ctx, service)
	if err != nil {
		return StorageUsage{}, publicError(err)
	}
	public := StorageUsage{
		Artifacts: usage.Artifacts, ArtifactBytes: usage.ArtifactBytes, Worktrees: usage.Worktrees, WorktreeBytes: usage.WorktreeBytes,
		Kept: make([]KeptWorktree, 0, len(usage.Kept)), Problems: usage.Problems,
	}
	for _, kept := range usage.Kept {
		public.Kept = append(public.Kept, KeptWorktree{
			Path: kept.Path, ProjectID: kept.ProjectID, ProjectName: kept.ProjectName, Branch: kept.Branch, TaskID: kept.TaskID,
			RunID: kept.RunID, Title: kept.Title, Reason: kept.Reason, KeptAt: kept.KeptAt, Bytes: kept.Bytes,
		})
	}
	return public, nil
}

// RemoveKeptWorktree removes a worktree a delete kept, if it has no
// uncommitted changes.
func (local *Local) RemoveKeptWorktree(ctx context.Context, path string) error {
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(app.RemoveKeptWorktreeOf(ctx, service, path))
}

func taskIDs(tasks []TaskID) []string {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, string(task))
	}
	return ids
}

func deleteOptionsOf(options DeleteOptions) app.DeleteOptions {
	return app.DeleteOptions{RemoveWorktrees: options.RemoveWorktrees, DeleteBranches: options.DeleteBranches}
}

func taskDeletePreviewOf(preview app.TaskDeletePreview) TaskDeletePreview {
	public := TaskDeletePreview{TaskID: preview.TaskID, ProjectID: preview.ProjectID, Title: preview.Title, Refused: preview.Refused, Runs: make([]RunDeletePreview, 0, len(preview.Runs))}
	for _, run := range preview.Runs {
		item := RunDeletePreview{RunID: run.RunID, Title: run.Title, State: run.State, FinishedAt: run.FinishedAt}
		if worktree := run.Worktree; worktree != nil {
			item.Worktree = &WorktreePreview{Path: worktree.Path, Bytes: worktree.Bytes, Removable: worktree.Removable, Reason: worktree.Reason}
		}
		if branch := run.Branch; branch != nil {
			item.Branch = &BranchPreview{ProjectID: branch.ProjectID, Name: branch.Name, Commit: branch.Commit, Unique: branch.Unique, Deletable: branch.Deletable, Reason: branch.Reason}
		}
		public.Runs = append(public.Runs, item)
	}
	return public
}

func deleteReportOf(report app.DeleteReport) DeleteReport {
	public := DeleteReport{Tasks: make([]TaskDeleteReport, 0, len(report.Tasks))}
	for _, task := range report.Tasks {
		item := TaskDeleteReport{
			TaskID: task.TaskID, RunID: task.RunID, Rows: make([]TableRows, 0, len(task.Rows)), Blobs: task.Blobs, BlobBytes: task.BlobBytes, KeptBlobs: task.KeptBlobs,
			Worktrees: make([]WorktreeOutcome, 0, len(task.Worktrees)), Branches: make([]BranchOutcome, 0, len(task.Branches)), Links: make([]DroppedLink, 0, len(task.Links)),
			Problems: task.Problems,
		}
		for _, rows := range task.Rows {
			item.Rows = append(item.Rows, TableRows{Table: rows.Table, Rows: rows.Rows})
		}
		for _, worktree := range task.Worktrees {
			item.Worktrees = append(item.Worktrees, WorktreeOutcome{RunID: worktree.RunID, Path: worktree.Path, Removed: worktree.Removed, Reason: worktree.Reason})
		}
		for _, branch := range task.Branches {
			item.Branches = append(item.Branches, BranchOutcome{RunID: branch.RunID, Name: branch.Name, Commit: branch.Commit, Unique: branch.Unique, Deleted: branch.Deleted, Reason: branch.Reason})
		}
		for _, link := range task.Links {
			item.Links = append(item.Links, DroppedLink{Tracker: link.Tracker, ID: link.ID, URL: link.URL})
		}
		public.Tasks = append(public.Tasks, item)
	}
	return public
}
