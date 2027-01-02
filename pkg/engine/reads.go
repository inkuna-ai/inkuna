package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/domain"
	internalengine "github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/storage/eventlog"
	"github.com/inkuna-ai/inkuna/internal/storage/notice"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// The engine's reads (docs/adr/012-engine-on-local.md): each reads the
// store, so it sees what any engine on the data directory recorded, and
// maps it to the public types.

// store is the engine's store, or ErrClosed. Callers outside an already-acquired
// operation use acquireStore so Close waits for them before closing the store.
func (local *Local) store() (*storage.Store, error) {
	store, err := local.engine.Store()
	if errors.Is(err, internalengine.ErrClosed) {
		return nil, ErrClosed
	}
	return store, err
}

// acquireStore acquires an in-flight slot and returns the engine's store,
// or ErrClosed once Close has begun.
func (local *Local) acquireStore() (*storage.Store, func(), error) {
	release, err := local.engine.Acquire()
	if errors.Is(err, internalengine.ErrClosed) {
		return nil, nil, ErrClosed
	}
	if err != nil {
		return nil, nil, err
	}
	store, err := local.store()
	if err != nil {
		release()
		return nil, nil, err
	}
	return store, release, nil
}

// service acquires an in-flight slot and returns the engine's service, for
// *Local's reads and changes the service serves, or ErrClosed once Close has
// begun. Close waits for the slot to be released.
func (local *Local) service() (*app.Service, func(), error) {
	_, release, err := local.acquireStore()
	if err != nil {
		return nil, nil, err
	}
	return local.engine.Service(), release, nil
}

// notFound maps the store's not-found to the engine's.
func notFound(err error, what string) error {
	if errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}

// Run reads one run.
func (local *Local) Run(ctx context.Context, id RunID) (Run, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return Run{}, err
	}
	defer release()
	return readRunByID(ctx, store, id)
}

// readRunByID reads one run from store, for Local and Reader alike.
func readRunByID(ctx context.Context, store *storage.Store, id RunID) (Run, error) {
	execution, err := store.Execution(ctx, string(id))
	if err != nil {
		return Run{}, notFound(err, "run "+string(id))
	}
	return runOf(ctx, store, execution)
}

// runOf maps a run's record, with what the store holds beside it: its plan's
// digest, what it waits on, what it spent, and its last event.
func runOf(ctx context.Context, store *storage.Store, execution storage.Execution) (Run, error) {
	run := Run{
		SchemaVersion: SchemaVersion, ID: RunID(execution.ID), Plan: PlanID(execution.WorkflowID), Project: ProjectID(execution.ProjectID),
		Task: TaskID(execution.TaskID), Title: execution.Title, State: RunState(execution.State), Round: execution.Round, Branch: execution.Branch,
		StartedAt: execution.StartedAt, FinishedAt: execution.FinishedAt,
		Limits: RunLimits{ActiveTimeMs: execution.Limits.ActiveTime.Milliseconds(), Calls: execution.Limits.Calls, CostMicros: execution.Limits.CostMicros},
	}
	now := store.Now()
	end := execution.FinishedAt
	if end.IsZero() {
		end = now
	}
	run.ElapsedMs, run.ActiveMs = max(end.Sub(execution.StartedAt).Milliseconds(), 0), execution.Active(now).Milliseconds()
	task, err := store.Task(ctx, execution.TaskID)
	if err != nil {
		return Run{}, fmt.Errorf("read the task of run %s: %w", execution.ID, err)
	}
	// A run from before plans were kept, whose task was planned again
	// since, has no plan to name; it is still read, without a digest.
	plan, err := store.ExecutionPlan(ctx, execution.ID)
	switch {
	case errors.Is(err, storage.ErrPlanNotKept):
	case err != nil:
		return Run{}, fmt.Errorf("read the plan of run %s: %w", execution.ID, err)
	default:
		if run.Digest, err = plandoc.Digest(task, plan); err != nil {
			return Run{}, err
		}
		for _, step := range plan.Steps {
			if step.ChecksNothing() {
				run.NothingChecked = append(run.NothingChecked, step.ID)
			}
		}
	}
	if run.ConfigurationHash, err = store.RunConfigurationHash(ctx, execution.ID); err != nil {
		return Run{}, err
	}
	waiting, err := store.InputsWhere(ctx, storage.InputFilter{Run: execution.ID, States: []string{storage.InputPending, storage.InputDelivering}})
	if err != nil {
		return Run{}, fmt.Errorf("read what run %s waits on: %w", execution.ID, err)
	}
	for _, input := range waiting {
		run.Waiting = append(run.Waiting, DecisionID(input.ID))
	}
	calls, err := store.RunUsage(ctx, execution.ID)
	if err != nil {
		return Run{}, fmt.Errorf("read what run %s spent: %w", execution.ID, err)
	}
	run.Cost = costOf(calls, execution.ID)
	micros, unpriced, err := store.RunCost(ctx, execution.ID)
	if err != nil {
		return Run{}, err
	}
	run.Used = RunUse{Calls: execution.Calls, CostMicros: micros, Unpriced: unpriced}
	if limited := execution.Limited; limited != nil {
		run.Limited = &event.Limit{Name: limited.Name, Max: limited.Max, Used: limited.Used, Unpriced: limited.Unpriced}
	}
	sequence, _, err := store.RunProgress(ctx, execution.ID)
	if err != nil {
		return Run{}, err
	}
	run.LastEvent = eventCursor(sequence)
	return run, nil
}

// costOf sums the model calls a run made, leaving out the planning calls
// its task made before it. Its cost is known only when every call's is,
// and is estimated when any call's was, even one priced at nothing.
func costOf(calls []domain.UsageRecord, run string) event.Usage {
	var total event.Usage
	var mine []domain.UsageRecord
	for _, call := range calls {
		if call.ExecutionID == run {
			mine = append(mine, call)
		}
	}
	used := domain.TotalUsage(mine)
	total.InputTokens, total.CacheWriteTokens, total.CacheReadTokens = int64(used.InputTokens), int64(used.CacheWriteTokens), int64(used.CacheReadTokens)
	total.OutputTokens, total.Turns, total.PremiumRequests = int64(used.OutputTokens), int64(used.Turns), domain.RequestsOf(used.PremiumMilli)
	cost := domain.TotalCost(mine)
	if len(mine) == 0 || cost.UnknownCalls > 0 {
		return total
	}
	micros := cost.BestMicros()
	total.CostMicros, total.CostSource = &micros, event.CostReported
	if slices.ContainsFunc(mine, func(call domain.UsageRecord) bool { return call.Cost.Source == domain.CostEstimated }) {
		total.CostSource = event.CostEstimated
	}
	return total
}

// The most runs a page holds, and how many when the query does not say.
const (
	maxRunsPage     = 200
	defaultRunsPage = 50
)

// Runs lists runs, newest first, a page at a time.
func (local *Local) Runs(ctx context.Context, query RunQuery) (RunPage, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return RunPage{}, err
	}
	defer release()
	return listRuns(ctx, store, query)
}

// listRuns reads a page of runs from store, for Local and Reader alike.
func listRuns(ctx context.Context, store *storage.Store, query RunQuery) (RunPage, error) {
	limit := query.Limit
	switch {
	case limit < 0:
		return RunPage{}, &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("a page holds at least one run, not %d", limit)}
	case limit == 0:
		limit = defaultRunsPage
	case limit > maxRunsPage:
		limit = maxRunsPage
	}
	filter := storage.RunFilter{Project: string(query.Project), Task: string(query.Task), Limit: limit + 1}
	for _, state := range query.States {
		if !slices.Contains(RunStates(), state) {
			return RunPage{}, &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("%q is not a run state", state)}
		}
		filter.States = append(filter.States, string(state))
	}
	if query.After != "" {
		after, err := decodeRunsCursor(query.After)
		if err != nil {
			return RunPage{}, err
		}
		filter.After = &after
	}
	executions, err := store.RunsWhere(ctx, filter)
	if err != nil {
		return RunPage{}, fmt.Errorf("list runs: %w", err)
	}
	page := RunPage{SchemaVersion: SchemaVersion, Runs: []Run{}}
	if len(executions) > limit {
		executions = executions[:limit]
		page.Next = encodeRunsCursor(executions[limit-1])
	}
	for _, execution := range executions {
		run, err := runOf(ctx, store, execution)
		if err != nil {
			return RunPage{}, err
		}
		page.Runs = append(page.Runs, run)
	}
	return page, nil
}

// A page's cursor is the last run it held: when it started, and its ID.
func encodeRunsCursor(last storage.Execution) Cursor {
	return Cursor(base64.RawURLEncoding.EncodeToString([]byte(last.StartedAt.UTC().Format(time.RFC3339Nano) + "\x00" + last.ID)))
}

func decodeRunsCursor(cursor Cursor) (storage.Execution, error) {
	invalid := &Refusal{Code: RefusalInvalid, Reason: "the page cursor is not one Runs gave"}
	data, err := base64.RawURLEncoding.DecodeString(string(cursor))
	if err != nil {
		return storage.Execution{}, invalid
	}
	started, id, found := strings.Cut(string(data), "\x00")
	at, err := time.Parse(time.RFC3339Nano, started)
	if !found || err != nil || id == "" {
		return storage.Execution{}, invalid
	}
	return storage.Execution{ID: id, StartedAt: at}, nil
}

// Decisions lists what runs wait on, or waited on, oldest first.
func (local *Local) Decisions(ctx context.Context, query DecisionQuery) ([]Decision, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return nil, err
	}
	defer release()
	return listDecisions(ctx, store, query)
}

// listDecisions reads decisions from store, for Local and Reader alike.
func listDecisions(ctx context.Context, store *storage.Store, query DecisionQuery) ([]Decision, error) {
	filter := storage.InputFilter{Run: string(query.Run), Project: string(query.Project)}
	for _, state := range query.States {
		switch state {
		case DecisionPending:
			filter.States = append(filter.States, storage.InputPending, storage.InputDelivering)
		case DecisionAnswered:
			filter.States = append(filter.States, storage.InputAnswered)
		case DecisionCancelled:
			filter.States = append(filter.States, storage.InputCanceled)
		default:
			return nil, &Refusal{Code: RefusalInvalid, Reason: fmt.Sprintf("%q is not a decision state", state)}
		}
	}
	inputs, err := store.InputsWhere(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	// Each verdict as the run's log recorded it when the gate was decided,
	// read once per run.
	verdicts := map[string]map[string]event.Verdict{}
	decisions := make([]Decision, 0, len(inputs))
	for _, input := range inputs {
		logged, known := verdicts[input.ExecutionID]
		if !known {
			if logged, err = store.GateVerdicts(ctx, input.ExecutionID); err != nil {
				return nil, err
			}
			verdicts[input.ExecutionID] = logged
		}
		decisions = append(decisions, decisionOf(input, logged[input.ID]))
	}
	return decisions, nil
}

// decisionOf maps an inbox item. logged is the verdict the run's log
// recorded when the gate was decided, which a later round does not change.
// An item answered before the log recorded verdicts has none, and its
// verdict is read from its answer.
func decisionOf(input storage.InputRequest, logged event.Verdict) Decision {
	gate := eventlog.GateOf(eventlog.Asked{ID: input.ID, Stage: input.StepID, Review: input.Review, CheckPause: input.CheckPause, SignIn: input.SignIn, Permission: len(input.Permissions) > 0})
	decision := Decision{
		SchemaVersion: SchemaVersion, ID: DecisionID(input.ID), Run: RunID(input.ExecutionID), Stage: input.StepID, Round: input.Round,
		Kind: gate.Kind, State: DecisionPending, AskedBy: input.AskedBy, Question: input.Question, Options: input.Options,
	}
	if gate.Kind == event.GateReview {
		decision.Target = input.ReviewTarget
	}
	for _, ask := range input.Permissions {
		if ask.Command != "" {
			decision.Asks = append(decision.Asks, ask.Command)
		} else {
			decision.Asks = append(decision.Asks, ask.Tool)
		}
	}
	switch input.State {
	case storage.InputAnswered:
		decision.State, decision.AnsweredBy, decision.Verdict = DecisionAnswered, input.AnsweredBy, logged
		if logged == "" {
			granted := input.Answer == storage.PermissionAllow || input.Answer == storage.SignInAccept
			decision.Verdict = eventlog.VerdictOf(gate.Kind, granted, input.Review && input.Answer != storage.ReviewApproved)
		}
	case storage.InputCanceled:
		decision.State = DecisionCancelled
	}
	return decision
}

// eventCursor is the cursor of a run's event: its number in the run. The
// start, before the first, is the empty cursor.
func eventCursor(sequence int64) Cursor {
	if sequence <= 0 {
		return ""
	}
	return Cursor(strconv.FormatInt(sequence, 10))
}

// eventSequence reads a RunEvents cursor; the empty cursor is the start.
func eventSequence(cursor Cursor) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	sequence, err := strconv.ParseInt(string(cursor), 10, 64)
	if err != nil || sequence < 0 {
		return 0, &Refusal{Code: RefusalInvalid, Reason: "the event cursor is not one RunEvents gave"}
	}
	return sequence, nil
}

// endedStates are the run states a run's events end in, unless it is sent
// back or resumed, which starts it again.
var endedStates = []string{string(RunCompleted), string(RunFailed), string(RunCancelled), string(RunInterrupted)}

// The most events a stream reads from the store at once, and how often it
// looks for more while the run is live.
const (
	eventPage         = 256
	eventPollInterval = 100 * time.Millisecond
)

// RunEvents streams a run's events after the cursor: those stored, then
// each as it is stored, once, in order. The store keeps every event for as
// long as the run's history, and the stream reads it a page at a time as
// the reader asks, so a slow reader never falls behind: it holds up nothing
// and is never sent ErrSubscriberBehind. Next returns io.EOF once the run
// has ended and every event is sent.
func (local *Local) RunEvents(ctx context.Context, id RunID, after Cursor) (EventStream, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return nil, err
	}
	defer release()
	return openRunEvents(ctx, local, store, id, after, local.eventPoll)
}

// storeSource is what an event stream reads through: the engine's store,
// or a Reader's, and a channel that closes once its owner starts closing.
type storeSource interface {
	acquireStore() (*storage.Store, func(), error)
	closing() <-chan struct{}
}

// closing is closed once Close has begun.
func (local *Local) closing() <-chan struct{} {
	return local.engine.Closing()
}

// openRunEvents opens a stream of run id's events after the cursor, read
// through source, whose store is store; poll 0 is eventPollInterval.
func openRunEvents(ctx context.Context, source storeSource, store *storage.Store, id RunID, after Cursor, poll time.Duration) (EventStream, error) {
	sequence, err := eventSequence(after)
	if err != nil {
		return nil, err
	}
	last, _, err := store.RunProgress(ctx, string(id))
	if err != nil {
		return nil, notFound(err, "run "+string(id))
	}
	// Every cursor this run's events gave is at or before its last stored
	// event. One past it names no event, and following it would wait for
	// one that may never come and then skip those before it.
	if sequence > last {
		return nil, &Refusal{Code: RefusalInvalid, Reason: "the event cursor is past the run's last event: it is not one RunEvents gave for this run"}
	}
	streamContext, cancel := context.WithCancel(ctx)
	if poll <= 0 {
		poll = eventPollInterval
	}
	return &eventStream{source: source, run: string(id), context: streamContext, cancel: cancel, after: sequence, poll: poll}, nil
}

// eventStream reads a run's events from the store.
type eventStream struct {
	source  storeSource
	run     string
	context context.Context
	cancel  context.CancelFunc
	poll    time.Duration
	// after is the number of the last event Next returned, and pending the
	// events read but not yet returned.
	after   int64
	pending []event.Event
}

// Next returns the next event, waiting for it while the run is live.
func (stream *eventStream) Next(ctx context.Context) (event.Event, error) {
	// The reads and the wait end with either context, so the caller's
	// deadline bounds them as well as the stream's life does.
	reading, stop := mergeContexts(ctx, stream.context)
	defer stop()
	for {
		// Checked before a buffered event too, so a closed or cancelled
		// stream sends nothing more and its cursor stays where it was.
		if err := stream.context.Err(); err != nil {
			return event.Event{}, err
		}
		if err := ctx.Err(); err != nil {
			return event.Event{}, err
		}
		select {
		case <-stream.source.closing():
			return event.Event{}, ErrClosed
		default:
		}
		if len(stream.pending) > 0 {
			next := stream.pending[0]
			stream.pending = stream.pending[1:]
			stream.after = next.Sequence
			return next, nil
		}
		store, release, err := stream.source.acquireStore()
		if err != nil {
			return event.Event{}, err
		}
		// Read together, so an ended run's last move is in what is read.
		last, state, err := store.RunProgress(reading, stream.run)
		if err != nil {
			release()
			return event.Event{}, notFound(err, "run "+stream.run)
		}
		if last > stream.after {
			events, err := store.RunEvents(reading, stream.run, stream.after, eventPage)
			release()
			if err != nil {
				return event.Event{}, notFound(err, "run "+stream.run)
			}
			stream.pending = events
			continue
		}
		release()
		if slices.Contains(endedStates, state) {
			return event.Event{}, io.EOF
		}
		timer := time.NewTimer(stream.poll)
		select {
		case <-timer.C:
		case <-stream.source.closing():
			timer.Stop()
			return event.Event{}, ErrClosed
		case <-reading.Done():
			timer.Stop()
			if err := stream.context.Err(); err != nil {
				return event.Event{}, err
			}
			return event.Event{}, ctx.Err()
		}
	}
}

// mergeContexts is a context that ends when either does, and a stop that
// frees it.
func mergeContexts(first, second context.Context) (context.Context, func()) {
	merged, cancel := context.WithCancel(first)
	unhook := context.AfterFunc(second, cancel)
	return merged, func() {
		unhook()
		cancel()
	}
}

// Cursor is the cursor of the last event Next returned.
func (stream *eventStream) Cursor() Cursor {
	return eventCursor(stream.after)
}

// Close ends the stream at once.
func (stream *eventStream) Close() error {
	stream.cancel()
	return nil
}

// The engine on this process implements Engine (docs/adr/010-engine-public-types.md).
var _ Engine = (*Local)(nil)

// Changes streams the engine's notices that query chooses, after the
// cursor: those kept, then each as it is written, once, in order. The empty
// cursor is now: the stream sends what changes from here. A cursor older
// than the notices kept, 7 days, is ErrCursorExpired: read the state again
// and subscribe from now. The stream reads the store a page at a time as
// the reader asks, so a slow reader holds up nothing and never falls
// behind. It does not end on its own.
func (local *Local) Changes(ctx context.Context, query ChangeQuery, after Cursor) (ChangeStream, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return nil, err
	}
	defer release()
	if err := store.PruneNotices(ctx); err != nil {
		return nil, err
	}
	var from int64
	if after == "" {
		if from, err = store.LastNotice(ctx); err != nil {
			return nil, err
		}
	} else if from, err = eventSequence(after); err != nil {
		return nil, &Refusal{Code: RefusalInvalid, Reason: "the change cursor is not one Changes gave"}
	}
	filter := notice.Filter{Project: string(query.Project)}
	for _, kind := range query.Kinds {
		filter.Kinds = append(filter.Kinds, notice.Kind(kind))
	}
	// Checked now, so an expired cursor is an error at once rather than at
	// the first read.
	if _, err := store.Notices(ctx, from, filter, 1); errors.Is(err, notice.ErrExpired) {
		return nil, fmt.Errorf("%w: changes after %s are no longer kept", ErrCursorExpired, after)
	} else if err != nil {
		return nil, err
	}
	streamContext, cancel := context.WithCancel(ctx)
	poll := local.eventPoll
	if poll <= 0 {
		poll = eventPollInterval
	}
	return &changeStream{local: local, filter: filter, context: streamContext, cancel: cancel, after: from, poll: poll}, nil
}

// changeStream reads the engine's notices from the store.
type changeStream struct {
	local   *Local
	filter  notice.Filter
	context context.Context
	cancel  context.CancelFunc
	poll    time.Duration
	// after is the number of the last notice Next returned, or the stream's
	// start, and pending the notices read but not yet returned.
	after   int64
	pending []notice.Notice
}

// Next returns the next notice, waiting for one.
func (stream *changeStream) Next(ctx context.Context) (Change, error) {
	reading, stop := mergeContexts(ctx, stream.context)
	defer stop()
	for {
		if err := stream.context.Err(); err != nil {
			return Change{}, err
		}
		if err := ctx.Err(); err != nil {
			return Change{}, err
		}
		select {
		case <-stream.local.engine.Closing():
			return Change{}, ErrClosed
		default:
		}
		if len(stream.pending) > 0 {
			next := stream.pending[0]
			stream.pending = stream.pending[1:]
			stream.after = next.Sequence
			return Change{
				SchemaVersion: SchemaVersion, Cursor: eventCursor(next.Sequence), Kind: ChangeKind(next.Kind), Project: ProjectID(next.Project),
				Run: RunID(next.Run), Decision: DecisionID(next.Decision), Time: next.Time,
			}, nil
		}
		store, release, err := stream.local.acquireStore()
		if err != nil {
			return Change{}, err
		}
		notices, err := store.Notices(reading, stream.after, stream.filter, eventPage)
		release()
		switch {
		case errors.Is(err, notice.ErrExpired):
			return Change{}, fmt.Errorf("%w: changes after %d are no longer kept", ErrCursorExpired, stream.after)
		case err != nil:
			return Change{}, err
		case len(notices) > 0:
			stream.pending = notices
			continue
		}
		timer := time.NewTimer(stream.poll)
		select {
		case <-timer.C:
		case <-stream.local.engine.Closing():
			timer.Stop()
			return Change{}, ErrClosed
		case <-reading.Done():
			timer.Stop()
			if err := stream.context.Err(); err != nil {
				return Change{}, err
			}
			return Change{}, ctx.Err()
		}
	}
}

// Cursor is the cursor of the last notice Next returned, or where the
// stream started.
func (stream *changeStream) Cursor() Cursor {
	if stream.after == 0 {
		return "0"
	}
	return eventCursor(stream.after)
}

// Close ends the stream at once.
func (stream *changeStream) Close() error {
	stream.cancel()
	return nil
}
