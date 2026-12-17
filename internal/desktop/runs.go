package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// operations makes the OperationID of each change the view asks for:
// desktop:<boot>:<n>, fresh for every call (docs/adr/014-desktop-engine-migration.md).
// Wails calls in-process and never retries, so an ID is never sent twice;
// it is there so the store keeps what each call did beside a headless
// caller's.
type operations struct {
	boot string
	next atomic.Uint64
}

func newOperations() *operations {
	var boot [6]byte
	_, _ = rand.Read(boot[:])
	return &operations{boot: hex.EncodeToString(boot[:])}
}

// id is the next OperationID.
func (ids *operations) id() engine.OperationID {
	return engine.OperationID(fmt.Sprintf("desktop:%s:%d", ids.boot, ids.next.Add(1)))
}

// forView is err as the view shows it: a refusal's reason, in Inkuna's
// wording, as the service gave it before the engine wrapped it.
func forView(err error) error {
	if refusal, ok := errors.AsType[*engine.Refusal](err); ok {
		return errors.New(refusal.Reason)
	}
	return err
}

// ResumeRequest is how the view resumes a stopped run: in the round the
// person saw it stop in, throwing away what its workspace holds first when
// they chose to, the paths they saw.
type ResumeRequest struct {
	Round   int      `json:"round"`
	Discard bool     `json:"discard"`
	Changes []string `json:"changes"`
}

// InputAnswer answers an inbox item as the inbox shows it: its run, its
// stage, and the round it was asked in.
type InputAnswer struct {
	InputID string `json:"inputId"`
	RunID   string `json:"runId"`
	StepID  string `json:"stepId"`
	Round   int    `json:"round"`
	Answer  string `json:"answer"`
}

// FeedbackRequest sends a run back with what to fix, in the round the
// person saw it in.
type FeedbackRequest struct {
	Round int            `json:"round"`
	Items []FeedbackItem `json:"items"`
}

// FeedbackItem is one thing to fix and the stage to fix it.
type FeedbackItem struct {
	Target string `json:"target"`
	Text   string `json:"text"`
}

// CancelWorkflowRun stops a run. A live run is signalled, and its state
// follows when it ends; a run paused for review is cancelled at once.
func (app *App) CancelWorkflowRun(runID string) (engine.Run, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	run, err := local.Cancel(ctx, engine.CancelRequest{OperationID: app.operations.id(), Run: engine.RunID(runID)})
	return run, forView(err)
}

// ResumeWorkflowRun starts a stopped run again where it stopped, in the
// round the person saw it stop in.
func (app *App) ResumeWorkflowRun(runID string, request ResumeRequest) (engine.Run, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	run, err := local.Resume(ctx, engine.ResumeRequest{
		OperationID: app.operations.id(), Run: engine.RunID(runID), Round: request.Round, Discard: request.Discard, Changes: request.Changes,
	})
	return run, forView(err)
}

// AnswerInput answers an inbox item. The inbox offers a permission's or a
// sign-in's options as words, the first granting it, and the engine takes
// them as Allow; any other item takes the text.
func (app *App) AnswerInput(request InputAnswer) (engine.Decision, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Decision{}, err
	}
	decide := engine.DecideRequest{
		OperationID: app.operations.id(), Decision: engine.DecisionID(request.InputID),
		Run: engine.RunID(request.RunID), Stage: request.StepID, Round: request.Round,
	}
	decisions, err := local.Decisions(ctx, engine.DecisionQuery{Run: decide.Run})
	if err != nil {
		return engine.Decision{}, forView(err)
	}
	var asked *engine.Decision
	if index := slices.IndexFunc(decisions, func(decision engine.Decision) bool { return decision.ID == decide.Decision }); index >= 0 {
		asked = &decisions[index]
	}
	if err := answerOf(asked, request.Answer, &decide); err != nil {
		return engine.Decision{}, err
	}
	decision, err := local.Decide(ctx, decide)
	return decision, forView(err)
}

// answerOf sets on decide the answer the inbox gave a decision, as the
// engine takes it: Allow for a permission or a sign-in, whose first option
// grants it; for a review, a reply in Messages, the changes it asks of the
// review's target alone; and Text for anything else. A decision not found
// is answered as text, and the engine says why it cannot be.
func answerOf(asked *engine.Decision, answer string, decide *engine.DecideRequest) error {
	switch {
	case asked == nil:
	case asked.Kind == event.GatePermission, asked.Kind == event.GateSignIn:
		chosen := slices.Index(asked.Options, answer)
		if chosen < 0 {
			return fmt.Errorf("answer with one of %q", asked.Options)
		}
		allow := chosen == 0
		decide.Allow = &allow
		return nil
	case asked.Kind == event.GateReview:
		if asked.Target == "" {
			return errors.New("this gate can only be approved, since no stage before it writes; approve it, or cancel the run")
		}
		if strings.TrimSpace(answer) == "" {
			return errors.New("an answer is required")
		}
		decide.Review = &engine.Review{Changes: []engine.ReviewChange{{Stage: asked.Target, Text: answer}}}
		return nil
	}
	decide.Text = answer
	return nil
}

// ApproveReview approves the review a run is paused at in the round the
// person saw it in, and returns the run as it is now.
func (app *App) ApproveReview(runID string, round int) (engine.Run, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	review, found, err := pendingReview(ctx, local, engine.RunID(runID), round)
	if err != nil {
		return engine.Run{}, forView(err)
	}
	if !found {
		return engine.Run{}, fmt.Errorf("this run is not paused for review in round %d; reload it", round)
	}
	if _, err := local.Decide(ctx, reviewed(review, app.operations.id(), &engine.Review{Approve: true})); err != nil {
		return engine.Run{}, forView(err)
	}
	run, err := local.Run(ctx, engine.RunID(runID))
	return run, forView(err)
}

// RequestChanges sends a run back with what to fix, and returns the run as
// it is now. A run paused for review answers that review; a run that ended
// has none, and is sent back on its own (SendBack), as is a review sent back
// with only the run's draft comments, which a review's answer cannot carry.
func (app *App) RequestChanges(runID string, request FeedbackRequest) (engine.Run, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Run{}, err
	}
	changes := make([]engine.ReviewChange, 0, len(request.Items))
	for _, item := range request.Items {
		changes = append(changes, engine.ReviewChange{Stage: item.Target, Text: item.Text})
	}
	review, found, err := pendingReview(ctx, local, engine.RunID(runID), request.Round)
	if err != nil {
		return engine.Run{}, forView(err)
	}
	if found && len(changes) > 0 {
		if _, err := local.Decide(ctx, reviewed(review, app.operations.id(), &engine.Review{Changes: changes})); err != nil {
			return engine.Run{}, forView(err)
		}
		run, err := local.Run(ctx, engine.RunID(runID))
		return run, forView(err)
	}
	run, err := local.SendBack(ctx, engine.SendBackRequest{OperationID: app.operations.id(), Run: engine.RunID(runID), Round: request.Round, Changes: changes})
	return run, forView(err)
}

// pendingReview is the review a run waits on in round, if it waits on one.
// A run paused for review waits on one per gate, and an answer to any
// decides them all.
func pendingReview(ctx context.Context, local *engine.Local, run engine.RunID, round int) (engine.Decision, bool, error) {
	decisions, err := local.Decisions(ctx, engine.DecisionQuery{Run: run, States: []engine.DecisionState{engine.DecisionPending}})
	if err != nil {
		return engine.Decision{}, false, err
	}
	for _, decision := range decisions {
		if decision.Kind == event.GateReview && decision.Round == round {
			return decision, true, nil
		}
	}
	return engine.Decision{}, false, nil
}

// reviewed is the answer to review, named as the person saw it.
func reviewed(review engine.Decision, id engine.OperationID, answer *engine.Review) engine.DecideRequest {
	return engine.DecideRequest{OperationID: id, Decision: review.ID, Run: review.Run, Stage: review.Stage, Round: review.Round, Review: answer}
}
