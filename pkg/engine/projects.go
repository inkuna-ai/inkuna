package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/worktree"
)

// The repositories an engine works in, their branches, and the pull
// requests of its runs. They are on *Local: they read and write
// repositories on this machine (docs/adr/014-desktop-engine-migration.md).
// Nothing here pushes but ShareSettings, which a person confirms by digest.

// Project is a repository connected to the engine.
type Project struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Repository     string `json:"repository"`
	DefaultRuntime string `json:"defaultRuntime"`
	CreatedAt      string `json:"createdAt"`
	// RemovedAt is when the project was removed; empty while connected.
	RemovedAt string `json:"removedAt,omitempty"`
}

// RepositoryCandidate is what connecting a folder would connect.
type RepositoryCandidate struct {
	// Path is the repository's root: the main checkout of the repository
	// the folder is in.
	Path string `json:"path"`
	// Name is the suggested project name.
	Name string `json:"name"`
	// Refused says why the folder cannot be connected; empty when it can.
	Refused string `json:"refused,omitempty"`
	// Restores names the removed project connecting this path brings
	// back, with its history.
	Restores string `json:"restores,omitempty"`
}

// RuntimeChoice is the default runtime a new project takes.
type RuntimeChoice struct {
	// Runtime is empty when none was set and no provider CLI is signed in.
	Runtime string `json:"runtime"`
	// Help says how to sign in, when Runtime is empty.
	Help string `json:"help,omitempty"`
}

// ProjectRemovalPreview is what removing a project would do.
type ProjectRemovalPreview struct {
	ProjectID  string `json:"projectId"`
	Name       string `json:"name"`
	Repository string `json:"repository"`
	// Refused says why the project cannot be removed now; empty when it can.
	Refused string `json:"refused,omitempty"`
	// Tasks and Runs count its history.
	Tasks int `json:"tasks"`
	Runs  int `json:"runs"`
	// Worktrees are its runs' worktrees still on disk, which removing the
	// project leaves, as it leaves the repository and every branch.
	Worktrees []string `json:"worktrees"`
}

// ProjectRemoval is a removed project, and how many tasks went with it.
type ProjectRemoval struct {
	Project      Project `json:"project"`
	DeletedTasks int     `json:"deletedTasks"`
}

// Branches are a project's branches, how each stands against its upstream
// and the base, and what the last change to them did.
type Branches struct {
	ProjectID  string          `json:"projectId"`
	Sync       SyncStatus      `json:"sync"`
	Settings   *SettingsStatus `json:"settings,omitempty"`
	FetchError string          `json:"fetchError,omitempty"`
	Update     *BranchUpdate   `json:"update,omitempty"`
	Deleted    *BranchDeletion `json:"deleted,omitempty"`
	Shared     *SettingsShare  `json:"shared,omitempty"`
}

// SyncStatus is how a repository's branches stand.
type SyncStatus struct {
	Repository string `json:"repository"`
	HasOrigin  bool   `json:"hasOrigin"`
	// Origin names origin as host/owner/repo.
	Origin string `json:"origin,omitempty"`
	Base   string `json:"base,omitempty"`
	// BaseRef is what BehindBase counts against: origin/<base> once
	// fetched, else the local <base>.
	BaseRef   string         `json:"baseRef,omitempty"`
	FetchedAt string         `json:"fetchedAt,omitempty"`
	Branches  []BranchStatus `json:"branches"`
	// Truncated says some branches were left out.
	Truncated bool `json:"truncated,omitempty"`
}

// BranchStatus is how one branch stands.
type BranchStatus struct {
	Name string `json:"name"`
	// Upstream is the branch it tracks, such as origin/main.
	Upstream string `json:"upstream,omitempty"`
	State    string `json:"state"`
	Ahead    int    `json:"ahead"`
	Behind   int    `json:"behind"`
	// BehindBase counts the base's commits the branch does not have.
	BehindBase  int    `json:"behindBase"`
	IsBase      bool   `json:"isBase,omitempty"`
	Commit      string `json:"commit"`
	CommittedAt string `json:"committedAt"`
	// CheckedOut is the checkout with the branch checked out; Main says it
	// is the repository's main checkout.
	CheckedOut string `json:"checkedOut,omitempty"`
	Main       bool   `json:"main,omitempty"`
	Dirty      bool   `json:"dirty,omitempty"`
	// Updatable says UpdateBranch would fast-forward it, or Reason why not.
	Updatable bool   `json:"updatable"`
	Reason    string `json:"reason,omitempty"`
	// Unique counts, for a branch without an upstream, the commits only it
	// has: what deleting it would drop.
	Unique int `json:"unique"`
	// Deletable says DeleteBranch would delete it, or DeleteReason why not.
	Deletable    bool   `json:"deletable"`
	DeleteReason string `json:"deleteReason,omitempty"`
}

// SettingsStatus is the repository's Inkuna settings edits not yet on the
// base, and whether they can be shared.
type SettingsStatus struct {
	BaseRef string           `json:"baseRef,omitempty"`
	Changes []SettingsChange `json:"changes"`
	// Digest identifies what a share would commit; a share commits only
	// the digest the person confirmed.
	Digest    string `json:"digest,omitempty"`
	Shareable bool   `json:"shareable"`
	Reason    string `json:"reason,omitempty"`
	// SharedOn names the branch an earlier share committed them on.
	SharedOn string `json:"sharedOn,omitempty"`
}

// SettingsChange is one settings file edited in the checkout.
type SettingsChange struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	// OnBase says the base already has it as the checkout does.
	OnBase bool `json:"onBase,omitempty"`
	// Conflict says the base changed it after the checkout's commit.
	Conflict bool `json:"conflict,omitempty"`
}

// BranchUpdate is a branch fast-forwarded to its upstream.
type BranchUpdate struct {
	Branch   string `json:"branch"`
	Upstream string `json:"upstream"`
	From     string `json:"from"`
	To       string `json:"to"`
	// CheckedOut is the checkout fast-forwarded with it.
	CheckedOut string `json:"checkedOut,omitempty"`
	// Kept counts the settings edits and untracked files left as they were;
	// Settled lists the edits the upstream already had.
	Kept    int      `json:"kept,omitempty"`
	Settled []string `json:"settled,omitempty"`
}

// BranchDeletion is a branch deleted at Commit, with how many commits only
// it had.
type BranchDeletion struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
	Unique int    `json:"unique"`
	// Worktree is the linked worktree removed with it.
	Worktree string `json:"worktree,omitempty"`
}

// SettingsShare is settings edits committed and shared.
type SettingsShare struct {
	Mode   string   `json:"mode"`
	Base   string   `json:"base"`
	Commit string   `json:"commit"`
	Files  []string `json:"files"`
	// Branch is the branch pushed for a pull request.
	Branch string `json:"branch,omitempty"`
	// URL is the pull request, or, when PullRequest is false, the page to
	// open one on.
	URL         string `json:"url,omitempty"`
	PullRequest bool   `json:"pullRequest,omitempty"`
	// Updated is the base's fast-forward after a push.
	Updated *BranchUpdate `json:"updated,omitempty"`
	// Note says what is left to do.
	Note string `json:"note,omitempty"`
}

// ProjectSync is a summary of how a project's branches stand.
type ProjectSync struct {
	ProjectID  string      `json:"projectId"`
	Summary    SyncSummary `json:"summary"`
	Fetched    bool        `json:"fetched,omitempty"`
	FetchError string      `json:"fetchError,omitempty"`
}

// SyncSummary counts a repository's branches that are out of step.
type SyncSummary struct {
	HasOrigin bool   `json:"hasOrigin"`
	Origin    string `json:"origin,omitempty"`
	Base      string `json:"base,omitempty"`
	FetchedAt string `json:"fetchedAt,omitempty"`
	// Checkout is the main checkout's branch, against its upstream; nil
	// when HEAD is detached.
	Checkout *BranchStatus `json:"checkout,omitempty"`
	Branches int           `json:"branches"`
	// OutOfSync counts branches behind, diverged from, or gone from their
	// upstream; NoUpstream those that track nothing.
	OutOfSync  int `json:"outOfSync"`
	NoUpstream int `json:"noUpstream"`
}

// PullRequestCheck is what checking runs' pull requests found.
type PullRequestCheck struct {
	// Checked counts the projects read now; Linked the branches a pull
	// request was found for.
	Checked int `json:"checked"`
	Linked  int `json:"linked"`
	// Removed lists worktrees removed because their pull request merged,
	// where the repository's cleanup says to.
	Removed []string `json:"removed"`
	// Problems say what could not be read or removed.
	Problems []string `json:"problems,omitempty"`
}

// InspectRepository says what connecting a folder would connect, or why it
// cannot be.
func (local *Local) InspectRepository(ctx context.Context, folder string) (RepositoryCandidate, error) {
	service, release, err := local.service()
	if err != nil {
		return RepositoryCandidate{}, err
	}
	defer release()
	candidate, err := app.InspectRepositoryOf(ctx, service, folder)
	if err != nil {
		return RepositoryCandidate{}, publicError(err)
	}
	return RepositoryCandidate{Path: candidate.Path, Name: candidate.Name, Refused: candidate.Refused, Restores: candidate.Restores}, nil
}

// ChooseRuntime is the default runtime a project connected now takes when
// none is given: the orchestrator's when one is set, else a provider CLI
// that is installed and signed in. It asks each CLI, so it can take seconds.
func (local *Local) ChooseRuntime(ctx context.Context) (RuntimeChoice, error) {
	service, release, err := local.service()
	if err != nil {
		return RuntimeChoice{}, err
	}
	defer release()
	choice, err := app.RuntimeChoiceOf(ctx, service)
	if err != nil {
		return RuntimeChoice{}, publicError(err)
	}
	return RuntimeChoice{Runtime: string(choice.Runtime), Help: choice.Help}, nil
}

// AddProject connects a repository as a project, or brings back a removed
// one with its history. A blank runtime takes ChooseRuntime's, and is
// refused when that is none.
func (local *Local) AddProject(ctx context.Context, name, repository, runtime string) (Project, error) {
	service, release, err := local.service()
	if err != nil {
		return Project{}, err
	}
	defer release()
	project, err := app.AddProjectOf(ctx, service, name, repository, runtime)
	if err != nil {
		return Project{}, publicError(err)
	}
	return projectOf(project), nil
}

// PreviewRemoveProject says what removing a project would do.
func (local *Local) PreviewRemoveProject(ctx context.Context, project ProjectID) (ProjectRemovalPreview, error) {
	service, release, err := local.service()
	if err != nil {
		return ProjectRemovalPreview{}, err
	}
	defer release()
	preview, err := app.PreviewRemoveProjectOf(ctx, service, string(project))
	if err != nil {
		return ProjectRemovalPreview{}, publicError(err)
	}
	return ProjectRemovalPreview{
		ProjectID: preview.ProjectID, Name: preview.Name, Repository: preview.Repository, Refused: preview.Refused,
		Tasks: preview.Tasks, Runs: preview.Runs, Worktrees: preview.Worktrees,
	}, nil
}

// RemoveProject disconnects a project, and deletes its history when asked.
// The repository, its branches, and its worktrees stay.
func (local *Local) RemoveProject(ctx context.Context, project ProjectID, deleteHistory bool) (ProjectRemoval, error) {
	service, release, err := local.service()
	if err != nil {
		return ProjectRemoval{}, err
	}
	defer release()
	removal, err := app.RemoveProjectOf(ctx, service, string(project), deleteHistory)
	if err != nil {
		return ProjectRemoval{}, publicError(err)
	}
	return ProjectRemoval{Project: projectOf(removal.Project), DeletedTasks: removal.DeletedTasks}, nil
}

// ProjectBranches reads how a project's branches stand, without fetching.
func (local *Local) ProjectBranches(ctx context.Context, project ProjectID) (Branches, error) {
	return local.branches(func(service *app.Service) (app.BranchSyncView, error) {
		return app.ProjectBranchesOf(ctx, service, string(project))
	})
}

// FetchProject fetches a project's origin, then reads its branches.
func (local *Local) FetchProject(ctx context.Context, project ProjectID) (Branches, error) {
	return local.branches(func(service *app.Service) (app.BranchSyncView, error) {
		return app.FetchProjectOf(ctx, service, string(project))
	})
}

// UpdateBranch fast-forwards a branch to its upstream, with its checkout
// when it has one, and never otherwise.
func (local *Local) UpdateBranch(ctx context.Context, project ProjectID, branch string) (Branches, error) {
	return local.branches(func(service *app.Service) (app.BranchSyncView, error) {
		return app.UpdateBranchOf(ctx, service, string(project), branch)
	})
}

// DeleteBranch deletes a branch without an upstream that is not the base,
// at the commit the person confirmed.
func (local *Local) DeleteBranch(ctx context.Context, project ProjectID, branch, commit string) (Branches, error) {
	return local.branches(func(service *app.Service) (app.BranchSyncView, error) {
		return app.DeleteBranchOf(ctx, service, string(project), branch, commit)
	})
}

// ShareSettings commits the repository's settings edits the person saw, by
// digest, and pushes them to the base or opens a pull request, as mode says.
func (local *Local) ShareSettings(ctx context.Context, project ProjectID, mode, digest string) (Branches, error) {
	return local.branches(func(service *app.Service) (app.BranchSyncView, error) {
		return app.ShareSettingsOf(ctx, service, string(project), mode, digest)
	})
}

// ProjectSync summarizes how a project's branches stand, fetching first
// when asked and the last fetch is stale.
func (local *Local) ProjectSync(ctx context.Context, project ProjectID, fetchIfStale bool) (ProjectSync, error) {
	service, release, err := local.service()
	if err != nil {
		return ProjectSync{}, err
	}
	defer release()
	sync, err := app.ProjectSyncOf(ctx, service, string(project), fetchIfStale)
	if err != nil {
		return ProjectSync{}, publicError(err)
	}
	summary := sync.Summary
	public := ProjectSync{ProjectID: sync.ProjectID, Fetched: sync.Fetched, FetchError: sync.FetchError, Summary: SyncSummary{
		HasOrigin: summary.HasOrigin, Origin: summary.Origin, Base: summary.Base, FetchedAt: summary.FetchedAt,
		Branches: summary.Branches, OutOfSync: summary.OutOfSync, NoUpstream: summary.NoUpstream,
	}}
	if summary.Checkout != nil {
		checkout := branchStatusOf(*summary.Checkout)
		public.Summary.Checkout = &checkout
	}
	return public, nil
}

// CheckPullRequests reads the pull requests of runs' branches, and removes
// the worktrees of those that merged where the repository's cleanup says
// to. A project read in the last few minutes is skipped unless force.
func (local *Local) CheckPullRequests(ctx context.Context, force bool) (PullRequestCheck, error) {
	service, release, err := local.service()
	if err != nil {
		return PullRequestCheck{}, err
	}
	defer release()
	check, err := app.CheckPullRequestsOf(ctx, service, force)
	if err != nil {
		return PullRequestCheck{}, publicError(err)
	}
	return PullRequestCheck{Checked: check.Checked, Linked: check.Linked, Removed: check.Removed, Problems: check.Problems}, nil
}

// branches runs read under an in-flight slot and gives its view in public
// types.
func (local *Local) branches(read func(*app.Service) (app.BranchSyncView, error)) (Branches, error) {
	service, release, err := local.service()
	if err != nil {
		return Branches{}, err
	}
	defer release()
	view, err := read(service)
	if err != nil {
		return Branches{}, publicError(err)
	}
	public := Branches{ProjectID: view.ProjectID, Sync: syncStatusOf(view.Sync), FetchError: view.FetchError, Update: branchUpdateOf(view.Update)}
	if settings := view.Settings; settings != nil {
		status := SettingsStatus{BaseRef: settings.BaseRef, Changes: make([]SettingsChange, 0, len(settings.Changes)), Digest: settings.Digest, Shareable: settings.Shareable, Reason: settings.Reason, SharedOn: settings.SharedOn}
		for _, change := range settings.Changes {
			status.Changes = append(status.Changes, SettingsChange{Path: change.Path, Kind: change.Kind, OnBase: change.OnBase, Conflict: change.Conflict})
		}
		public.Settings = &status
	}
	if deleted := view.Deleted; deleted != nil {
		public.Deleted = &BranchDeletion{Branch: deleted.Branch, Commit: deleted.Commit, Unique: deleted.Unique, Worktree: deleted.Worktree}
	}
	if shared := view.Shared; shared != nil {
		public.Shared = &SettingsShare{
			Mode: shared.Mode, Base: shared.Base, Commit: shared.Commit, Files: shared.Files, Branch: shared.Branch, URL: shared.URL,
			PullRequest: shared.PullRequest, Updated: branchUpdateOf(shared.Updated), Note: shared.Note,
		}
	}
	return public, nil
}

func projectOf(project app.ProjectView) Project {
	return Project{
		ID: project.ID, Name: project.Name, Repository: project.Repository, DefaultRuntime: string(project.DefaultRuntime),
		CreatedAt: project.CreatedAt, RemovedAt: project.RemovedAt,
	}
}

func syncStatusOf(sync worktree.SyncStatus) SyncStatus {
	public := SyncStatus{
		Repository: sync.Repository, HasOrigin: sync.HasOrigin, Origin: sync.Origin, Base: sync.Base, BaseRef: sync.BaseRef,
		FetchedAt: sync.FetchedAt, Branches: make([]BranchStatus, 0, len(sync.Branches)), Truncated: sync.Truncated,
	}
	for _, branch := range sync.Branches {
		public.Branches = append(public.Branches, branchStatusOf(branch))
	}
	return public
}

func branchStatusOf(branch worktree.BranchSync) BranchStatus {
	return BranchStatus{
		Name: branch.Name, Upstream: branch.Upstream, State: branch.State, Ahead: branch.Ahead, Behind: branch.Behind, BehindBase: branch.BehindBase,
		IsBase: branch.IsBase, Commit: branch.Commit, CommittedAt: branch.CommittedAt, CheckedOut: branch.CheckedOut, Main: branch.Main, Dirty: branch.Dirty,
		Updatable: branch.Updatable, Reason: branch.Reason, Unique: branch.Unique, Deletable: branch.Deletable, DeleteReason: branch.DeleteReason,
	}
}

func branchUpdateOf(update *worktree.BranchUpdate) *BranchUpdate {
	if update == nil {
		return nil
	}
	return &BranchUpdate{
		Branch: update.Branch, Upstream: update.Upstream, From: update.From, To: update.To,
		CheckedOut: update.CheckedOut, Kept: update.Kept, Settled: update.Settled,
	}
}
