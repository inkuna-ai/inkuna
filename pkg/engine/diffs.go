package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/diff"
)

// A run's changes, as the desktop's Changes view reads them: what its
// branch changed, file by file and line by line, its commits, and which
// files a person marked viewed. They are on *Local, not Engine: they read
// the run's worktree, which is on this machine
// (docs/adr/010-engine-public-types.md).

// DiffScope is what part of a run's changes to read.
type DiffScope struct {
	Kind DiffScopeKind `json:"kind"`
	// Commit is the commit of a commit scope.
	Commit string `json:"commit,omitempty"`
	// From and To are the ends of a range scope.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// DiffScopeKind is what part of a run's changes a DiffScope covers.
type DiffScopeKind string

const (
	// DiffBranch is everything on the run's branch: its base to the
	// branch's tip as it is now.
	DiffBranch DiffScopeKind = "branch"
	// DiffCommit is one commit on the branch.
	DiffCommit DiffScopeKind = "commit"
	// DiffRange is the changes between two commits on the branch, such as
	// those since a review round.
	DiffRange DiffScopeKind = "range"
)

// Diff is the files a run changed in a scope, with their line counts but no
// patches, which FilePatch reads one file at a time.
type Diff struct {
	// From and To are the commits compared. Read each file's patch with a
	// range scope of these two, so the patches match the list even when
	// the branch moves on in between.
	From      string     `json:"from"`
	To        string     `json:"to"`
	Files     []DiffFile `json:"files"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
}

// DiffFile is one file of a Diff.
type DiffFile struct {
	// Path is the file's path after the change, or before it for a deleted
	// file. OldPath is where a renamed or copied file came from.
	Path    string     `json:"path"`
	OldPath string     `json:"oldPath,omitempty"`
	Status  FileStatus `json:"status"`
	// OldMode and NewMode are git's file modes, such as 100644.
	OldMode string `json:"oldMode,omitempty"`
	NewMode string `json:"newMode,omitempty"`
	// Similarity is git's score for a rename or copy, 0 to 100.
	Similarity int  `json:"similarity,omitempty"`
	Binary     bool `json:"binary,omitempty"`
	Additions  int  `json:"additions"`
	Deletions  int  `json:"deletions"`
	// Generated marks lockfiles, build output, and paths the repository
	// marks as generated.
	Generated bool `json:"generated,omitempty"`
	// Blob is the hash of the file's content after the change, or before
	// it for a deleted file. A viewed mark is kept against it.
	Blob string `json:"blob,omitempty"`
}

// FileStatus is how a file changed. It is an open set: a reader shows a
// status it does not know as modified.
type FileStatus string

const (
	FileAdded    FileStatus = "added"
	FileModified FileStatus = "modified"
	FileDeleted  FileStatus = "deleted"
	FileRenamed  FileStatus = "renamed"
	FileCopied   FileStatus = "copied"
)

// FilePatch is one file of a run's changes, line by line.
type FilePatch struct {
	File DiffFile `json:"file"`
	From string   `json:"from"`
	To   string   `json:"to"`
	// Language names the lexer that highlighted the file, if one did.
	Language string `json:"language,omitempty"`
	Hunks    []Hunk `json:"hunks"`
	// Bytes and Lines measure the patch, counted up to the hard caps.
	Bytes int `json:"bytes"`
	Lines int `json:"lines"`
	// NewTotal is how many lines the newer version of the file has, or 0
	// when there is none or it is over the soft cap.
	NewTotal int `json:"newTotal,omitempty"`
	// TooLarge is set when the patch was not loaded, with the Reason.
	// Loadable says it is under the hard caps, so it can be loaded anyway.
	TooLarge bool   `json:"tooLarge,omitempty"`
	Loadable bool   `json:"loadable,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Hunk is a run of changed lines and the context around them.
type Hunk struct {
	// Header is the whole @@ line, and Section the function or heading git
	// found for it.
	Header   string     `json:"header"`
	Section  string     `json:"section,omitempty"`
	OldStart int        `json:"oldStart"`
	OldLines int        `json:"oldLines"`
	NewStart int        `json:"newStart"`
	NewLines int        `json:"newLines"`
	Lines    []DiffLine `json:"lines"`
}

// DiffLine is one line of a patch.
type DiffLine struct {
	Kind LineKind `json:"kind"`
	// Old and New are the line's numbers in each version; an added line
	// has no old number and a deleted line no new one.
	Old  int    `json:"old,omitempty"`
	New  int    `json:"new,omitempty"`
	Text string `json:"text"`
	// CRLF is set when the line ended in a carriage return, which Text
	// leaves out.
	CRLF bool `json:"crlf,omitempty"`
	// NoNewline marks the last line of a version with no newline at its
	// end.
	NoNewline bool `json:"noNewline,omitempty"`
	// Spans split Text for highlighting and for changes within the line.
	Spans []Span `json:"spans,omitempty"`
}

// LineKind is what a patch line does.
type LineKind string

const (
	LineContext LineKind = "context"
	LineAdded   LineKind = "added"
	LineDeleted LineKind = "deleted"
)

// Span is part of a line's text, with the highlighting class it takes and
// whether it changed within the line.
type Span struct {
	Text    string `json:"text"`
	Class   string `json:"class,omitempty"`
	Changed bool   `json:"changed,omitempty"`
}

// FileExcerpt is unchanged lines of a file around a patch's hunks.
type FileExcerpt struct {
	Lines []DiffLine `json:"lines"`
	// NewTotal is how many lines the newer version of the file has.
	NewTotal int `json:"newTotal"`
}

// Commit is a commit on a run's branch.
type Commit struct {
	Hash      string `json:"hash"`
	ShortHash string `json:"shortHash"`
	Subject   string `json:"subject"`
	Body      string `json:"body,omitempty"`
	Author    string `json:"author"`
	Date      string `json:"date"`
	// StepID and Agent name the stage that made it, when Inkuna did;
	// External marks one Inkuna has no record of, such as one made by hand.
	StepID   string `json:"stepId,omitempty"`
	Agent    string `json:"agent,omitempty"`
	External bool   `json:"external,omitempty"`
	// Merge marks a commit with more than one parent; its counts are
	// against its first parent.
	Merge     bool `json:"merge,omitempty"`
	Files     int  `json:"files"`
	Additions int  `json:"additions"`
	Deletions int  `json:"deletions"`
}

// ViewedFile is a file a person marked viewed, at the blob they viewed.
type ViewedFile struct {
	Path string `json:"path"`
	Blob string `json:"blob"`
}

// RunChanges lists the files a run changed in scope, with their line counts
// but no patches.
func (local *Local) RunChanges(ctx context.Context, run RunID, scope DiffScope) (Diff, error) {
	service, release, err := local.service()
	if err != nil {
		return Diff{}, err
	}
	defer release()
	change, err := app.RunChangesOf(ctx, service, string(run), scopeOf(scope))
	if err != nil {
		return Diff{}, publicError(err)
	}
	files := make([]DiffFile, 0, len(change.Files))
	for _, file := range change.Files {
		files = append(files, diffFileOf(file))
	}
	return Diff{From: change.From, To: change.To, Files: files, Additions: change.Additions, Deletions: change.Deletions}, nil
}

// FilePatch reads one file of a run's changes in scope. A patch over 1 MB
// or 20,000 lines comes back TooLarge unless loadAnyway is set, which reads
// it up to 10 MB or 200,000 lines; past that it is never read.
func (local *Local) FilePatch(ctx context.Context, run RunID, scope DiffScope, path string, loadAnyway bool) (FilePatch, error) {
	service, release, err := local.service()
	if err != nil {
		return FilePatch{}, err
	}
	defer release()
	patch, err := app.RunFilePatchOf(ctx, service, string(run), scopeOf(scope), path, loadAnyway)
	if err != nil {
		return FilePatch{}, publicError(err)
	}
	hunks := make([]Hunk, 0, len(patch.Hunks))
	for _, hunk := range patch.Hunks {
		hunks = append(hunks, Hunk{
			Header: hunk.Header, Section: hunk.Section, OldStart: hunk.OldStart, OldLines: hunk.OldLines,
			NewStart: hunk.NewStart, NewLines: hunk.NewLines, Lines: linesOf(hunk.Lines),
		})
	}
	return FilePatch{
		File: diffFileOf(patch.File), From: patch.From, To: patch.To, Language: patch.Language, Hunks: hunks,
		Bytes: patch.Bytes, Lines: patch.Lines, NewTotal: patch.NewTotal, TooLarge: patch.TooLarge, Loadable: patch.Loadable, Reason: patch.Reason,
	}, nil
}

// FileExcerpt reads unchanged lines of a file in a run's changes, to show
// the context around its hunks: count lines from newStart in the newer
// version, numbered from oldStart in the older one.
func (local *Local) FileExcerpt(ctx context.Context, run RunID, scope DiffScope, path string, oldStart, newStart, count int) (FileExcerpt, error) {
	service, release, err := local.service()
	if err != nil {
		return FileExcerpt{}, err
	}
	defer release()
	excerpt, err := app.RunFileExcerptOf(ctx, service, string(run), scopeOf(scope), path, oldStart, newStart, count)
	if err != nil {
		return FileExcerpt{}, publicError(err)
	}
	return FileExcerpt{Lines: linesOf(excerpt.Lines), NewTotal: excerpt.NewTotal}, nil
}

// RunCommits lists the commits on a run's branch, oldest first.
func (local *Local) RunCommits(ctx context.Context, run RunID) ([]Commit, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	commits, err := app.RunCommitsOf(ctx, service, string(run))
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]Commit, 0, len(commits))
	for _, commit := range commits {
		public = append(public, Commit{
			Hash: commit.Hash, ShortHash: commit.ShortHash, Subject: commit.Subject, Body: commit.Body, Author: commit.Author, Date: commit.Date,
			StepID: commit.StepID, Agent: commit.Agent, External: commit.External, Merge: commit.Merge,
			Files: commit.Files, Additions: commit.Additions, Deletions: commit.Deletions,
		})
	}
	return public, nil
}

// RunViewed lists the files marked viewed in a run's changes, each at the
// blob it was marked on. A file whose blob changed since is not viewed.
func (local *Local) RunViewed(ctx context.Context, run RunID) ([]ViewedFile, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	viewed, err := app.RunViewedOf(ctx, service, string(run))
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]ViewedFile, 0, len(viewed))
	for _, file := range viewed {
		public = append(public, ViewedFile{Path: file.Path, Blob: file.Blob})
	}
	return public, nil
}

// SetFileViewed marks a file of a run's changes viewed at its blob, or
// clears that mark.
func (local *Local) SetFileViewed(ctx context.Context, run RunID, path, blob string, viewed bool) error {
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(app.SetFileViewedOf(ctx, service, string(run), path, blob, viewed))
}

func scopeOf(scope DiffScope) diff.Scope {
	return diff.Scope{Kind: diff.ScopeKind(scope.Kind), Commit: scope.Commit, From: scope.From, To: scope.To}
}

func diffFileOf(file diff.File) DiffFile {
	return DiffFile{
		Path: file.Path, OldPath: file.OldPath, Status: FileStatus(file.Status), OldMode: file.OldMode, NewMode: file.NewMode,
		Similarity: file.Similarity, Binary: file.Binary, Additions: file.Additions, Deletions: file.Deletions, Generated: file.Generated, Blob: file.Blob,
	}
}

func linesOf(lines []diff.Line) []DiffLine {
	public := make([]DiffLine, 0, len(lines))
	for _, line := range lines {
		var spans []Span
		for _, span := range line.Spans {
			spans = append(spans, Span{Text: span.Text, Class: span.Class, Changed: span.Changed})
		}
		public = append(public, DiffLine{Kind: LineKind(line.Kind), Old: line.Old, New: line.New, Text: line.Text, CRLF: line.CRLF, NoNewline: line.NoNewline, Spans: spans})
	}
	return public
}
