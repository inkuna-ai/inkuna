package app

import (
	"github.com/inkuna-ai/inkuna/internal/diff"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// The run detail's changes, checks, and comments as the service served
// them before they moved onto pkg/engine (docs/adr/014-desktop-engine-migration.md).
// They are kept here, for this package's tests, so Wails, which binds
// every exported method of Service, no longer offers them to the view.

var (
	_ diff.Scope
	_ storage.ViewedFile
)

func (service *Service) RunChanges(runID string, scope diff.Scope) (diff.Change, error) {
	return RunChangesOf(service, runID, scope)
}

func (service *Service) RunFilePatch(runID string, scope diff.Scope, path string, loadAnyway bool) (diff.FilePatch, error) {
	return RunFilePatchOf(service, runID, scope, path, loadAnyway)
}

func (service *Service) RunCommits(runID string) ([]BranchCommit, error) {
	return RunCommitsOf(service, runID)
}

func (service *Service) RunFileExcerpt(runID string, scope diff.Scope, path string, oldStart, newStart, count int) (diff.FileExcerpt, error) {
	return RunFileExcerptOf(service, runID, scope, path, oldStart, newStart, count)
}

func (service *Service) RunViewed(runID string) ([]storage.ViewedFile, error) {
	return RunViewedOf(service, runID)
}

func (service *Service) SetFileViewed(runID, path, blob string, viewed bool) error {
	return SetFileViewedOf(service, runID, path, blob, viewed)
}

func (service *Service) RunChecks(runID string) ([]CheckView, error) {
	return RunChecksOf(service, runID)
}

func (service *Service) CheckLog(checkID string, from int) (CheckLogView, error) {
	return CheckLogOf(service, checkID, from)
}

func (service *Service) RunComments(runID, to string) (CommentsView, error) {
	return RunCommentsOf(service, runID, to)
}

func (service *Service) SaveComment(runID string, draft CommentDraft) error {
	return SaveCommentOf(service, runID, draft)
}

func (service *Service) DeleteComment(runID, id string) error {
	return DeleteCommentOf(service, runID, id)
}

func (service *Service) ResolveThread(runID, id string, resolved bool) error {
	return ResolveThreadOf(service, runID, id, resolved)
}

func (service *Service) CommentTarget(runID, path, side string, line int) (string, error) {
	return CommentTargetOf(service, runID, path, side, line)
}
