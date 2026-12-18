package engine

import (
	"context"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// A run's checks and its review comments, as the desktop's Changes view
// reads and writes them. They are on *Local: a check's log and a draft
// comment are this machine's (docs/adr/014-desktop-engine-migration.md).

// Check is one command an evaluation stage ran.
type Check struct {
	ID string `json:"id"`
	// ExecutionID, StepID, and StepRunID are the run, its stage, and the
	// stage's run the check belongs to.
	ExecutionID string `json:"executionId"`
	StepID      string `json:"stepId"`
	StepRunID   string `json:"stepRunId"`
	// StepTitle is the stage's title in the run's plan.
	StepTitle string `json:"stepTitle,omitempty"`
	// Position is the command's place among its stage's commands.
	Position int      `json:"position"`
	Argv     []string `json:"argv"`
	Status   string   `json:"status"`
	// ExitCode is set once the command has exited; one that could not
	// start, or was stopped, has none.
	ExitCode   *int      `json:"exitCode,omitempty"`
	StartedAt  time.Time `json:"startedAt,omitempty"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	// DurationMs is how long the command ran, so far for a running one.
	DurationMs int64 `json:"durationMs"`
	// LogBytes is how much the command wrote, and LogCut says the kept log
	// left part of it out.
	LogDigest string `json:"logDigest,omitempty"`
	LogBytes  int64  `json:"logBytes"`
	LogCut    bool   `json:"logCut,omitempty"`
	// Error says why the command could not start.
	Error string `json:"error,omitempty"`
}

// CheckLog is part of a check's log.
type CheckLog struct {
	// Text is the log from byte Offset to byte End. Reset says it is the
	// whole log, to replace what the reader has. A reader asks for more
	// from End, so offsets count bytes.
	Text   string `json:"text"`
	Offset int    `json:"offset"`
	End    int    `json:"end"`
	Reset  bool   `json:"reset"`
	// Running says the command is still writing.
	Running bool `json:"running"`
	// Cut says output was left out between the log's head and tail; Bytes
	// is how much the command wrote.
	Cut   bool  `json:"cut"`
	Bytes int64 `json:"bytes"`
}

// Comments are a run's comment threads, placed on its changes as of a
// commit, and what a new comment may do now.
type Comments struct {
	Threads []CommentThread `json:"threads"`
	// Targets are the stages a comment may go to.
	Targets []ReviewTarget `json:"targets"`
	// Refusal says why comments cannot be written now, if they cannot.
	Refusal string `json:"refusal,omitempty"`
	// To is the commit the threads are placed on.
	To string `json:"to,omitempty"`
}

// CommentThread is comments on a range of lines of one file.
type CommentThread struct {
	ID         string `json:"id"`
	Path       string `json:"path"`
	Side       string `json:"side"`
	Line       int    `json:"line"`
	EndLine    int    `json:"endLine"`
	Round      int    `json:"round"`
	State      string `json:"state"`
	ResolvedBy string `json:"resolvedBy,omitempty"`
	// Outdated says its lines changed since, in OutdatedRound; Unplaced
	// that they are not in the changes it is placed on.
	Outdated      bool      `json:"outdated,omitempty"`
	OutdatedRound int       `json:"outdatedRound,omitempty"`
	Unplaced      bool      `json:"unplaced,omitempty"`
	Comments      []Comment `json:"comments"`
}

// Comment is one comment of a thread: a person's, or a stage's reply.
type Comment struct {
	ID       string `json:"id"`
	ThreadID string `json:"threadId"`
	Body     string `json:"body"`
	// Target is the stage it goes to.
	Target string `json:"target"`
	State  string `json:"state"`
	// Round is the round it was sent in, Item its feedback item, and
	// Status and Note the stage's reply to it.
	Round     int       `json:"round,omitempty"`
	Item      string    `json:"item,omitempty"`
	Status    string    `json:"status,omitempty"`
	Note      string    `json:"note,omitempty"`
	Excerpt   string    `json:"excerpt,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ReviewTarget is a stage a review's changes may go to.
type ReviewTarget struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Agent string `json:"agent"`
}

// CommentDraft writes a draft comment: a new thread's first comment, when
// ThreadID is empty, a reply in a thread, or a change to a draft by ID.
type CommentDraft struct {
	ID       string `json:"id,omitempty"`
	ThreadID string `json:"threadId,omitempty"`
	Path     string `json:"path,omitempty"`
	Side     string `json:"side,omitempty"`
	Line     int    `json:"line,omitempty"`
	EndLine  int    `json:"endLine,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Body     string `json:"body"`
	Target   string `json:"target"`
}

// RunChecks lists the checks of a run's evaluation stages, in the order
// they were recorded.
func (local *Local) RunChecks(ctx context.Context, run RunID) ([]Check, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	checks, err := app.RunChecksOf(ctx, service, string(run))
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]Check, 0, len(checks))
	for _, check := range checks {
		public = append(public, checkOf(check.CheckRecord, check.StepTitle, check.DurationMs))
	}
	return public, nil
}

// CheckLog reads a check's log. While the command runs it is the log so
// far, from byte from; once the command has ended it is the stored log,
// whole.
func (local *Local) CheckLog(ctx context.Context, checkID string, from int) (CheckLog, error) {
	service, release, err := local.service()
	if err != nil {
		return CheckLog{}, err
	}
	defer release()
	log, err := app.CheckLogOf(ctx, service, checkID, from)
	if err != nil {
		return CheckLog{}, publicError(err)
	}
	return CheckLog{Text: log.Text, Offset: log.Offset, End: log.End, Reset: log.Reset, Running: log.Running, Cut: log.Cut, Bytes: log.Bytes}, nil
}

// RunComments lists a run's comment threads placed on its changes as of
// to, a commit on the branch, or its tip when to is empty, and says
// whether comments can be written now and for which stages.
func (local *Local) RunComments(ctx context.Context, run RunID, to string) (Comments, error) {
	service, release, err := local.service()
	if err != nil {
		return Comments{}, err
	}
	defer release()
	view, err := app.RunCommentsOf(ctx, service, string(run), to)
	if err != nil {
		return Comments{}, publicError(err)
	}
	comments := Comments{Threads: make([]CommentThread, 0, len(view.Threads)), Targets: make([]ReviewTarget, 0, len(view.Targets)), Refusal: view.Refusal, To: view.To}
	for _, thread := range view.Threads {
		public := CommentThread{
			ID: thread.ID, Path: thread.Path, Side: thread.Side, Line: thread.Line, EndLine: thread.EndLine, Round: thread.Round, State: thread.State,
			ResolvedBy: thread.ResolvedBy, Outdated: thread.Outdated, OutdatedRound: thread.OutdatedRound, Unplaced: thread.Unplaced,
			Comments: make([]Comment, 0, len(thread.Comments)),
		}
		for _, comment := range thread.Comments {
			public.Comments = append(public.Comments, Comment{
				ID: comment.ID, ThreadID: comment.ThreadID, Body: comment.Body, Target: comment.Target, State: comment.State, Round: comment.Round,
				Item: comment.Item, Status: comment.Status, Note: comment.Note, Excerpt: comment.Excerpt, CreatedAt: comment.CreatedAt, UpdatedAt: comment.UpdatedAt,
			})
		}
		comments.Threads = append(comments.Threads, public)
	}
	for _, target := range view.Targets {
		comments.Targets = append(comments.Targets, ReviewTarget{ID: target.ID, Title: target.Title, Agent: target.Agent})
	}
	return comments, nil
}

// SaveComment writes a draft. Drafts are written only while the run can be
// sent back, for a stage it can be sent back to, and a new thread only on
// lines of the branch's changes as they are now.
func (local *Local) SaveComment(ctx context.Context, run RunID, draft CommentDraft) error {
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(app.SaveCommentOf(ctx, service, string(run), app.CommentDraft{
		ID: draft.ID, ThreadID: draft.ThreadID, Path: draft.Path, Side: draft.Side, Line: draft.Line, EndLine: draft.EndLine,
		Commit: draft.Commit, Body: draft.Body, Target: draft.Target,
	}))
}

// DeleteComment deletes a draft, and the thread it started when it was the
// thread's only comment. A sent comment stays: it is part of a round.
func (local *Local) DeleteComment(ctx context.Context, run RunID, id string) error {
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(app.DeleteCommentOf(ctx, service, string(run), id))
}

// ResolveThread resolves a thread for the person, or reopens it to reply.
func (local *Local) ResolveThread(ctx context.Context, run RunID, id string, resolved bool) error {
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(app.ResolveThreadOf(ctx, service, string(run), id, resolved))
}

func checkOf(record storage.CheckRecord, title string, durationMs int64) Check {
	return Check{
		ID: record.ID, ExecutionID: record.ExecutionID, StepID: record.StepID, StepRunID: record.StepRunID, StepTitle: title,
		Position: record.Position, Argv: record.Argv, Status: record.Status, ExitCode: record.ExitCode,
		StartedAt: record.StartedAt, FinishedAt: record.FinishedAt, DurationMs: durationMs,
		LogDigest: record.LogDigest, LogBytes: record.LogBytes, LogCut: record.LogCut, Error: record.Error,
	}
}
