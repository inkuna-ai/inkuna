package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/timing"
	"github.com/inkuna-ai/inkuna/internal/worktree"
	"github.com/inkuna-ai/inkuna/pkg/event"
)

// ErrPatchUnavailable is what Patch returns, wrapped with why, for a run
// whose patch cannot be written as it was hashed: it never had a workspace,
// its hash was not recorded, its commits are gone, or what git writes for
// them now has another hash. Test for it with errors.Is.
var ErrPatchUnavailable = errors.New("the run's patch is not available")

// Manifest reads a run's manifest: what it took and produced, and the
// configuration it ran under.
func (local *Local) Manifest(ctx context.Context, id RunID) (Manifest, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return Manifest{}, err
	}
	defer release()
	return manifestOf(ctx, store, id)
}

// Manifest reads a run's manifest: what it took and produced, and the
// configuration it ran under.
func (reader *Reader) Manifest(ctx context.Context, id RunID) (Manifest, error) {
	store, release, err := reader.acquireStore()
	if err != nil {
		return Manifest{}, err
	}
	defer release()
	return manifestOf(ctx, store, id)
}

// Patch writes the patch a run produced, made again from its repository,
// and returns what names it. It writes nothing unless the patch has the
// hash the run recorded, and otherwise returns ErrPatchUnavailable.
func (local *Local) Patch(ctx context.Context, id RunID, writer io.Writer) (ManifestPatch, error) {
	store, release, err := local.acquireStore()
	if err != nil {
		return ManifestPatch{}, err
	}
	defer release()
	return writePatch(ctx, store, id, writer)
}

// Patch writes the patch a run produced, made again from its repository,
// and returns what names it. It writes nothing unless the patch has the
// hash the run recorded, and otherwise returns ErrPatchUnavailable.
func (reader *Reader) Patch(ctx context.Context, id RunID, writer io.Writer) (ManifestPatch, error) {
	store, release, err := reader.acquireStore()
	if err != nil {
		return ManifestPatch{}, err
	}
	defer release()
	return writePatch(ctx, store, id, writer)
}

// manifestOf reads a run's manifest from store, for Local and Reader alike.
func manifestOf(ctx context.Context, store *storage.Store, id RunID) (Manifest, error) {
	// The run's state is read first: once a run has ended, all it recorded
	// is there to read after it.
	execution, err := store.Execution(ctx, string(id))
	if err != nil {
		return Manifest{}, notFound(err, "run "+string(id))
	}
	run, err := runOf(ctx, store, execution)
	if err != nil {
		return Manifest{}, err
	}
	split, err := store.RunTime(ctx, execution.ID)
	if err != nil {
		return Manifest{}, fmt.Errorf("split the time of run %s: %w", id, err)
	}
	// Without its plan, a run from before plans were kept still has the
	// stages it attempted.
	plan, err := store.ExecutionPlan(ctx, execution.ID)
	if err != nil && !errors.Is(err, storage.ErrPlanNotKept) {
		return Manifest{}, fmt.Errorf("read the plan of run %s: %w", id, err)
	}
	history, err := store.PlanHistory(ctx, execution.ID)
	if err != nil {
		return Manifest{}, err
	}
	taken, err := store.RunConfigurations(ctx, execution.ID)
	if err != nil {
		return Manifest{}, err
	}
	decisions, err := listDecisions(ctx, store, DecisionQuery{Run: id})
	if err != nil {
		return Manifest{}, err
	}
	calls, err := store.RunUsage(ctx, execution.ID)
	if err != nil {
		return Manifest{}, fmt.Errorf("read what run %s spent: %w", id, err)
	}
	counts, err := store.CountsPlanning(ctx, execution)
	if err != nil {
		return Manifest{}, err
	}
	patch, err := patchOf(ctx, store, execution)
	if err != nil {
		return Manifest{}, err
	}
	// A task has one plan, so its planning calls are that plan's.
	planning := slices.DeleteFunc(slices.Clone(calls), func(call domain.UsageRecord) bool { return call.ExecutionID != "" })
	own := slices.DeleteFunc(slices.Clone(calls), func(call domain.UsageRecord) bool { return call.ExecutionID == "" })
	counted := own
	usage := ManifestUsage{Run: callsOf(own)}
	if counts {
		planned := callsOf(planning)
		usage.Planning, counted = &planned, calls
	}
	usage.Total = callsOf(counted)

	manifest := Manifest{
		SchemaVersion: ManifestVersion, Run: id, Task: TaskID(execution.TaskID),
		Plan:  ManifestPlan{ID: PlanID(execution.WorkflowID), Digest: known(run.Digest), Revised: history.Edited},
		Final: slices.Contains([]RunState{RunCompleted, RunFailed, RunCancelled, RunInterrupted}, run.State), State: run.State,
		Configuration: configurationOf(taken), RoutingPolicyVersion: known(plan.RoutingPolicyVersion), Runtimes: []ManifestRuntime{},
		PricingVersion: only(counted, func(call domain.UsageRecord) (int, bool) {
			return call.Cost.PricingVersion, call.Cost.PricingVersion != 0
		}),
		Time: timeOf(run, split), Rounds: make([]ManifestRound, 0, len(split.Rounds)),
		Stages: stagesTaken(plan, split, own), Decisions: make([]ManifestDecision, 0, len(decisions)), Usage: usage, Patch: patch,
	}
	if rounds := manifest.Configuration.Rounds; len(rounds) > 0 {
		last := rounds[len(rounds)-1]
		manifest.InkunaVersion, manifest.Runtimes = last.InkunaVersion, last.Runtimes
	}
	if limited := run.Limited; limited != nil {
		manifest.Limited = &ManifestLimit{Name: limited.Name, Max: limited.Max, Used: limited.Used, Unpriced: limited.Unpriced}
	}
	for _, round := range split.Rounds {
		manifest.Rounds = append(manifest.Rounds, ManifestRound{Round: round.Number, Cause: known(round.Cause)})
	}
	for _, decision := range decisions {
		manifest.Decisions = append(manifest.Decisions, ManifestDecision{
			ID: decision.ID, Kind: decision.Kind, Stage: decision.Stage, Round: decision.Round, State: decision.State, Verdict: known(decision.Verdict),
		})
	}
	manifest.Record = recordOf(manifest, execution.StartedAt, own, counted)
	if split.Parts != nil {
		retries := split.CallsAgain + split.RetriedAttempts
		manifest.Record.RetryCount = &retries
	}
	if approvals := history.Approvals; approvals > 0 {
		for _, decision := range decisions {
			if decision.State == DecisionAnswered && slices.Contains([]event.GateKind{event.GateReview, event.GatePermission, event.GateSignIn}, decision.Kind) {
				approvals++
			}
		}
		manifest.Record.ApprovalCount = &approvals
	}
	return manifest, nil
}

// known is value, or nil when it is the zero one, which stands for not
// recorded.
func known[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}

// only is the one value every call has, leaving out the calls that have
// none, or nil when none has one or they differ.
func only[T comparable](calls []domain.UsageRecord, of func(domain.UsageRecord) (T, bool)) *T {
	var found *T
	for _, call := range calls {
		value, ok := of(call)
		switch {
		case !ok:
		case found == nil:
			found = &value
		case *found != value:
			return nil
		}
	}
	return found
}

func configurationOf(taken []storage.RunConfiguration) ManifestConfiguration {
	configuration := ManifestConfiguration{Rounds: make([]ManifestConfigurationRound, 0, len(taken))}
	for _, one := range taken {
		round := ManifestConfigurationRound{Round: one.Round, InkunaVersion: known(one.InkunaVersion), Hash: known(one.Hash), Parts: one.Parts, Runtimes: []ManifestRuntime{}}
		for _, runtime := range one.Runtimes {
			round.Runtimes = append(round.Runtimes, ManifestRuntime{Name: string(runtime.Name), Version: runtime.Version})
		}
		configuration.Hash, configuration.Parts = round.Hash, round.Parts
		configuration.Rounds = append(configuration.Rounds, round)
	}
	return configuration
}

func timeOf(run Run, split timing.Split) ManifestTime {
	taken := ManifestTime{ElapsedMs: run.ElapsedMs, ActiveMs: &run.ActiveMs}
	if split.Parts == nil {
		// A run from before active time was kept has none stored.
		taken.ActiveMs = known(run.ActiveMs)
		return taken
	}
	parts := *split.Parts
	total := parts.TotalMs()
	// The log's own figure, so the parts add up to it to the millisecond.
	taken.TotalMs, taken.ElapsedMs = &total, parts.ElapsedMs()
	taken.Parts = &ManifestTimeParts{
		PlanningMs: parts.PlanningMs, PlanApprovalMs: parts.PlanApprovalMs, QueueMs: parts.QueueMs, ExecutionMs: parts.ExecutionMs, CheckMs: parts.CheckMs,
		RemediationMs: parts.RemediationMs, RetryMs: parts.RetryMs, WaitingMs: parts.WaitingMs, StoppedMs: parts.StoppedMs, OtherMs: parts.OtherMs,
	}
	return taken
}

// stagesTaken are the plan's stages with what the run did in each, then
// those it attempted that the plan, edited since, no longer has.
func stagesTaken(plan domain.WorkflowSpec, split timing.Split, calls []domain.UsageRecord) []ManifestStage {
	stages := make([]ManifestStage, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		stage := ManifestStage{ID: step.ID, Kind: known(string(step.Kind)), Agent: known(step.Agent), Runtime: known(string(step.Runtime)), Attempts: []ManifestAttempt{}}
		if chosen := step.ModelSelection; chosen != nil {
			stage.Model, stage.Effort = known(chosen.Model), known(chosen.ReasoningEffort)
		}
		stages = append(stages, stage)
	}
	for _, attempted := range split.Stages {
		index := slices.IndexFunc(stages, func(stage ManifestStage) bool { return stage.ID == attempted.ID })
		if index < 0 {
			stages = append(stages, ManifestStage{ID: attempted.ID, Attempts: []ManifestAttempt{}})
			index = len(stages) - 1
		}
		for _, attempt := range attempted.Attempts {
			one := ManifestAttempt{ID: attempt.ID, Round: attempt.Round, Outcome: known(attempt.Outcome), Error: known(attempt.Code), DurationMs: attempt.DurationMs, WaitingMs: attempt.WaitingMs}
			// Without the run's queueing, its wait for a slot cannot be told
			// from the attempt's own.
			if split.Parts != nil {
				one.QueuedMs = &attempt.QueuedMs
			}
			stages[index].Attempts = append(stages[index].Attempts, one)
		}
	}
	for index := range stages {
		models := []string{}
		for _, call := range calls {
			if name := call.ModelName(); call.StepID == stages[index].ID && name != "" {
				models = append(models, name)
			}
		}
		slices.Sort(models)
		stages[index].Models = slices.Compact(models)
	}
	return stages
}

// callsOf adds up calls. Every prompt has tokens, so a call with none in it
// is one whose runtime did not report its input, as Copilot does not. One
// that reported its input and no output reported that it wrote none.
func callsOf(calls []domain.UsageRecord) ManifestCalls {
	total := ManifestCalls{Calls: len(calls)}
	var input, cacheWrite, cacheRead, output, reasoning, reported, estimated int64
	var confidence domain.ConfidenceCounts
	for _, call := range calls {
		used := call.Usage
		readInput := used.TotalInputTokens() > 0
		if !readInput {
			total.InputUnreported++
		}
		if !readInput && used.OutputTokens == 0 {
			total.OutputUnreported++
		}
		if used.ReasoningTokens == nil {
			total.ReasoningUnreported++
		} else {
			reasoning += int64(*used.ReasoningTokens)
		}
		input, cacheWrite, cacheRead = input+int64(used.InputTokens), cacheWrite+int64(used.CacheWriteTokens), cacheRead+int64(used.CacheReadTokens)
		output += int64(used.OutputTokens)
		switch call.Cost.Source {
		case domain.CostReported:
			reported += call.Cost.Micros
		case domain.CostEstimated:
			estimated += call.Cost.Micros
		default:
			total.Unpriced++
		}
		total.PremiumMilli += used.PremiumMilli
		confidence = confidence.Add(call.Confidence)
	}
	total.Confidence = ManifestConfidence(confidence)
	// A sum none of the calls had a figure for is not a measurement.
	sum := func(value int64, missing int) *int64 {
		if len(calls) > 0 && missing == len(calls) {
			return nil
		}
		return &value
	}
	total.InputTokens, total.CacheWriteTokens, total.CacheReadTokens = sum(input, total.InputUnreported), sum(cacheWrite, total.InputUnreported), sum(cacheRead, total.InputUnreported)
	total.OutputTokens, total.ReasoningTokens = sum(output, total.OutputUnreported), sum(reasoning, total.ReasoningUnreported)
	total.CostMicros, total.ReportedMicros, total.EstimatedMicros = sum(reported+estimated, total.Unpriced), sum(reported, total.Unpriced), sum(estimated, total.Unpriced)
	return total
}

// recordOf fills in the run record from the manifest. created is when the
// run was, own its worker and peer calls, and counted those the usage
// totals cover.
func recordOf(manifest Manifest, created time.Time, own, counted []domain.UsageRecord) RunRecord {
	record := RunRecord{Status: manifest.State, DurationMs: manifest.Time.TotalMs}
	if total := manifest.Time.TotalMs; total != nil {
		// What is before the run was created is planning and its approval.
		started := created.Add(-time.Duration(*total-manifest.Time.ElapsedMs) * time.Millisecond).UTC().Truncate(time.Millisecond)
		record.StartedAt = &started
	}
	if patch := manifest.Patch; patch != nil {
		record.RepoSHA, record.PatchHash = &patch.Base, patch.SHA256
	}
	rounds := manifest.Configuration.Rounds
	changed := func(round ManifestConfigurationRound) bool {
		return round.Hash == nil || rounds[0].Hash == nil || *round.Hash != *rounds[0].Hash
	}
	if !slices.ContainsFunc(rounds, changed) {
		record.ConfigHash = manifest.Configuration.Hash
	}
	if !slices.ContainsFunc(own, func(call domain.UsageRecord) bool { return call.ModelName() == "" }) {
		record.ModelID = only(own, func(call domain.UsageRecord) (string, bool) { return call.ModelName(), true })
	}
	if runtime := only(own, func(call domain.UsageRecord) (string, bool) { return string(call.Runtime), true }); runtime != nil {
		record.RuntimeVersion = versionOf(*runtime, rounds)
	}
	total := manifest.Usage.Total
	if total.InputUnreported == 0 {
		input := *total.InputTokens + *total.CacheWriteTokens
		record.InputTokens, record.CachedTokens = &input, total.CacheReadTokens
	}
	if total.OutputUnreported == 0 {
		record.OutputTokens = total.OutputTokens
	}
	if total.ReasoningUnreported == 0 {
		record.ReasoningTokens = total.ReasoningTokens
	}
	// A call priced at nothing still has a source, which the sums cannot say.
	priced := func(source string) bool {
		return slices.ContainsFunc(counted, func(call domain.UsageRecord) bool { return call.Cost.Source == source })
	}
	reported, estimated := priced(domain.CostReported), priced(domain.CostEstimated)
	switch {
	case total.Unpriced > 0:
		record.CostSource = known(RecordCostUnknown)
	case reported && estimated:
		record.CostSource = known(RecordCostMixed)
	case reported:
		record.CostSource = known(RecordCostReported)
	case estimated:
		record.CostSource = known(RecordCostEstimated)
	}
	if total.Unpriced == 0 {
		dollars := float64(*total.CostMicros) / 1_000_000
		record.CostUSD = &dollars
	}
	return record
}

// versionOf is the one version a runtime answered with each time the run
// took its configuration, or nil when it changed or one is not known. A
// configuration whose plan did not use the runtime says nothing of it.
func versionOf(runtime string, rounds []ManifestConfigurationRound) *string {
	var version *string
	for _, round := range rounds {
		index := slices.IndexFunc(round.Runtimes, func(asked ManifestRuntime) bool { return asked.Name == runtime })
		if index < 0 {
			// Not asked yet, or not to be told from it.
			if len(round.Runtimes) == 0 {
				return nil
			}
			continue
		}
		answered := round.Runtimes[index].Version
		if answered == nil || version != nil && *version != *answered {
			return nil
		}
		version = answered
	}
	return version
}

// noPatch is the hash of a patch that changes nothing.
var noPatch = hex.EncodeToString(sha256.New().Sum(nil))

// patchOf names the patch a run produced, or is nil for a run that never
// had a workspace, or did not record the commit it started from.
func patchOf(ctx context.Context, store *storage.Store, execution storage.Execution) (*ManifestPatch, error) {
	if execution.BaseCommit == "" {
		return nil, nil
	}
	uncommitted, err := store.Uncommitted(ctx, execution.ID)
	if err != nil {
		return nil, err
	}
	patch := &ManifestPatch{Base: execution.BaseCommit, Head: execution.BaseCommit, SHA256: known(noPatch), Uncommitted: uncommitted}
	commits, err := store.Commits(ctx, execution.ID)
	if err != nil {
		return nil, fmt.Errorf("read the commits of run %s: %w", execution.ID, err)
	}
	if len(commits) > 0 {
		last := commits[len(commits)-1]
		patch.Head, patch.Tree, patch.SHA256 = last.Hash, known(last.Tree), known(last.PatchSHA256)
	}
	return patch, nil
}

// writePatch writes a run's patch for Local and Reader alike. The patch is
// made in a temporary file and hashed there, so writer gets all of the
// patch that was recorded or nothing.
func writePatch(ctx context.Context, store *storage.Store, id RunID, writer io.Writer) (ManifestPatch, error) {
	execution, err := store.Execution(ctx, string(id))
	if err != nil {
		return ManifestPatch{}, notFound(err, "run "+string(id))
	}
	patch, err := patchOf(ctx, store, execution)
	if err != nil {
		return ManifestPatch{}, err
	}
	switch {
	case patch == nil:
		return ManifestPatch{}, fmt.Errorf("%w: run %s has no workspace on record", ErrPatchUnavailable, id)
	case patch.SHA256 == nil:
		return ManifestPatch{}, fmt.Errorf("%w: the hash of run %s's last commit, %s, was not recorded, so its patch cannot be checked", ErrPatchUnavailable, id, patch.Head)
	case patch.Head == patch.Base:
		return *patch, nil
	}
	// The project's repository shares the objects of every worktree it had,
	// so the patch outlives the run's.
	project, err := store.Project(ctx, execution.ProjectID)
	if err != nil {
		return ManifestPatch{}, fmt.Errorf("read the project of run %s: %w", id, err)
	}
	made, err := os.CreateTemp("", "inkuna-patch-*")
	if err != nil {
		return ManifestPatch{}, fmt.Errorf("prepare the patch of run %s: %w", id, err)
	}
	defer func() {
		_ = made.Close()
		_ = os.Remove(made.Name())
	}()
	sum := sha256.New()
	if err := worktree.WritePatch(ctx, project.Repository, patch.Base, patch.Head, io.MultiWriter(made, sum)); err != nil {
		if ctx.Err() != nil {
			return ManifestPatch{}, fmt.Errorf("make the patch of run %s: %w", id, ctx.Err())
		}
		return ManifestPatch{}, fmt.Errorf("%w: run %s's commits could not be read from %s: %w", ErrPatchUnavailable, id, project.Repository, err)
	}
	if hash := hex.EncodeToString(sum.Sum(nil)); hash != *patch.SHA256 {
		return ManifestPatch{}, fmt.Errorf("%w: git now writes the patch of run %s with the hash %s, and the run recorded %s", ErrPatchUnavailable, id, hash, *patch.SHA256)
	}
	if _, err := made.Seek(0, io.SeekStart); err != nil {
		return ManifestPatch{}, fmt.Errorf("read the patch of run %s: %w", id, err)
	}
	if _, err := io.Copy(writer, made); err != nil {
		return ManifestPatch{}, fmt.Errorf("write the patch of run %s: %w", id, err)
	}
	return *patch, nil
}
