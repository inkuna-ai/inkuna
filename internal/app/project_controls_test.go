package app

// Projects, branch sync, trackers, pull requests, and stories as the
// service served them before they moved off it
// (docs/adr/014-desktop-engine-migration.md). They are kept here, for this
// package's tests, so Wails, which binds every exported method of Service,
// no longer offers them to the view.

func (service *Service) ImportLinearIssue(reference string) (LinearIssueView, error) {
	return ImportLinearIssueOf(service.context(), service, reference)
}

func (service *Service) MarkStoryDone(runID string) (StoryDoneView, error) {
	return MarkStoryDoneOf(service.context(), service, runID)
}

func (service *Service) ProjectBranches(projectID string) (BranchSyncView, error) {
	return ProjectBranchesOf(service.context(), service, projectID)
}

func (service *Service) FetchProject(projectID string) (BranchSyncView, error) {
	return FetchProjectOf(service.context(), service, projectID)
}

func (service *Service) UpdateBranch(projectID, branch string) (BranchSyncView, error) {
	return UpdateBranchOf(service.context(), service, projectID, branch)
}

func (service *Service) DeleteBranch(projectID, branch, commit string) (BranchSyncView, error) {
	return DeleteBranchOf(service.context(), service, projectID, branch, commit)
}

func (service *Service) ProjectSync(projectID string, fetchIfStale bool) (ProjectSyncView, error) {
	return ProjectSyncOf(service.context(), service, projectID, fetchIfStale)
}

func (service *Service) RetryTrackerChange(runID, changeID string) (TrackerChangeView, error) {
	return RetryTrackerChangeOf(service.context(), service, runID, changeID)
}

func (service *Service) ShareSettings(projectID, mode, digest string) (BranchSyncView, error) {
	return ShareSettingsOf(service.context(), service, projectID, mode, digest)
}

func (service *Service) CheckPullRequests(force bool) (PullRequestCheck, error) {
	return CheckPullRequestsOf(service.context(), service, force)
}

func (service *Service) InspectRepository(folder string) (RepositoryCandidate, error) {
	return InspectRepositoryOf(service.context(), service, folder)
}

func (service *Service) AddProject(name, repository, runtimeName string) (ProjectView, error) {
	return AddProjectOf(service.context(), service, name, repository, runtimeName)
}

func (service *Service) PreviewRemoveProject(projectID string) (ProjectRemovalPreview, error) {
	return PreviewRemoveProjectOf(service.context(), service, projectID)
}

func (service *Service) RemoveProject(projectID string, deleteHistory bool) (ProjectRemoval, error) {
	return RemoveProjectOf(service.context(), service, projectID, deleteHistory)
}
