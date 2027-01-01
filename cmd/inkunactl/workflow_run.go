package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/storage"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

// The commands that change state open an engine and own what they start
// or reopen until it ends or pauses at a review gate, then close it
// (docs/adr/002-foreground-cli-runs.md).
const (
	workflowPlanUsage    = "usage: inkunactl workflow plan [--json] [--project ID|PATH] [--title TEXT] [--kind KIND] [--criterion TEXT]... [--constraint TEXT]... [--label NAME]... [--rule NAME] [--restaff] [--timeout DURATION] [--operation-id KEY] (OBJECTIVE | --from RUN_ID)"
	workflowApproveUsage = "usage: inkunactl workflow approve [--json] --plan PLAN_ID --digest SHA256 [--timeout DURATION] [--operation-id KEY]\n" +
		"       inkunactl workflow approve [--json | --jsonl] --run RUN_ID --decision DECISION_ID --stage STAGE --round N (--approve | --request-changes TEXT [--to STAGE]) [--non-interactive] [--no-wait] [--answers FILE] [--timeout DURATION] [--wait-timeout DURATION] [--operation-id KEY]"
	workflowRunUsage    = "usage: inkunactl workflow run [--json | --jsonl] (--approval APPROVAL_ID | --plan PLAN_ID --digest SHA256 | [plan flags] OBJECTIVE) [--round N] [--start-over] [--non-interactive] [--no-wait] [--answers FILE] [--timeout DURATION] [--wait-timeout DURATION] [--operation-id KEY]"
	workflowDryRunUsage = "usage: inkunactl workflow run --dry-run [--json] [--project ID|PATH] [--title TEXT] [--kind KIND] [--criterion TEXT]... [--constraint TEXT]... [--label NAME]... [--rule NAME] [--restaff] [--timeout DURATION] OBJECTIVE"
	workflowResumeUsage = "usage: inkunactl workflow resume [--json | --jsonl] --round N [--discard] [--change PATH]... [--non-interactive] [--no-wait] [--answers FILE] [--timeout DURATION] [--wait-timeout DURATION] [--operation-id KEY] RUN_ID"
	workflowCancelUsage = "usage: inkunactl workflow cancel [--json] [--timeout DURATION] [--operation-id KEY] RUN_ID"
)

// driveFlags are the flags of the commands that follow a run.
type driveFlags struct {
	noWait      bool
	answersPath string
	operationID string
	timeout     time.Duration
	waitTimeout time.Duration
}

func (flags *driveFlags) define(set *flag.FlagSet) {
	set.BoolVar(&flags.noWait, "no-wait", false, "exit paused at a review gate even with a terminal")
	set.StringVar(&flags.answersPath, "answers", "", "answer mid-step questions from this YAML or JSON file when not interactive")
	defineTimeout(set, &flags.timeout)
	set.DurationVar(&flags.waitTimeout, "wait-timeout", 0, "how long a person is given to answer each prompt (default: inkuna.yaml's timeouts.approval)")
	set.StringVar(&flags.operationID, "operation-id", "", "the key of this invocation's operation IDs, so a retry sends the same requests")
}

// options decodes --answers, before any engine is opened, and decides
// whether the person is asked.
func (cmd workflowCommand) driveOptions(flags driveFlags, parsed parsedArgs) (driveOptions, error) {
	if err := positiveTimeouts(parsed.set, map[string]time.Duration{"timeout": flags.timeout, "wait-timeout": flags.waitTimeout}); err != nil {
		return driveOptions{}, err
	}
	options := driveOptions{noWait: flags.noWait, key: operationKey(flags.operationID), waitTimeout: cmd.answerTimeout(flags.waitTimeout)}
	if cmd.interactive != nil {
		options.interactive = *cmd.interactive && !parsed.nonInteractive
	} else {
		options.interactive = !isNonInteractive(parsed.nonInteractive, cmd.stdin)
	}
	if flags.answersPath != "" {
		book, err := loadAnswerBook(flags.answersPath)
		if err != nil {
			return driveOptions{}, err
		}
		options.answers = book
	}
	return options, nil
}

// operationKey is --operation-id, or a key of this invocation's own.
func operationKey(given string) string {
	if strings.TrimSpace(given) != "" {
		return strings.TrimSpace(given)
	}
	return newOperationKey()
}

// taskFlagNames are the flags taskFlags defines.
var taskFlagNames = []string{"project", "title", "kind", "criterion", "constraint", "label", "rule", "restaff", "from"}

// taskFlags are the flags that describe a task to plan.
type taskFlags struct {
	project, title, kind, rule, from string
	criteria, constraints, labels    stringList
	restaff                          bool
}

func (flags *taskFlags) define(set *flag.FlagSet) {
	set.StringVar(&flags.project, "project", "", "the project's ID or repository path (default: the repository holding the current directory)")
	set.StringVar(&flags.title, "title", "", "the task's title")
	set.StringVar(&flags.kind, "kind", "implementation", "the kind of task, which chooses the rule that shapes the plan")
	set.Var(&flags.criteria, "criterion", "an acceptance criterion (repeatable)")
	set.Var(&flags.constraints, "constraint", "a constraint (repeatable)")
	set.Var(&flags.labels, "label", "a label (repeatable)")
	set.StringVar(&flags.rule, "rule", "", "the rule that shapes the plan instead of the one the task matches")
	set.BoolVar(&flags.restaff, "restaff", false, "staff the plan again even when an identical plan's staffing is kept")
	set.StringVar(&flags.from, "from", "", "plan a rerun of this stopped run instead of a new task")
}

// check refuses a task the flags cannot describe, before any engine opens.
func (flags taskFlags) check(objective []string) error {
	if flags.from != "" {
		if len(objective) > 0 || flags.title != "" || len(flags.criteria) > 0 || len(flags.constraints) > 0 || len(flags.labels) > 0 || flags.project != "" {
			return usageError{err: errors.New("--from plans the stopped run's own task: give no objective, project, or task flags with it")}
		}
		return nil
	}
	if strings.TrimSpace(strings.Join(objective, " ")) == "" {
		return usageError{err: errors.New("give the task's objective, or --from RUN_ID")}
	}
	return nil
}

// planRequest is the request the flags and the objective describe; check
// has accepted them.
func (cmd workflowCommand) planRequest(ctx context.Context, local *pkgengine.Local, flags taskFlags, objective []string, operation pkgengine.OperationID) (pkgengine.PlanRequest, error) {
	request := pkgengine.PlanRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: operation, Rule: flags.rule, Restaff: flags.restaff}
	if flags.from != "" {
		run, err := local.Run(ctx, pkgengine.RunID(flags.from))
		if err != nil {
			return request, err
		}
		request.Project, request.From = run.Project, run.ID
		return request, nil
	}
	text := strings.TrimSpace(strings.Join(objective, " "))
	project, err := cmd.resolveProject(ctx, flags.project)
	if err != nil {
		return request, err
	}
	request.Project = project
	request.Task = &pkgengine.TaskRequest{Title: flags.title, Objective: text, AcceptanceCriteria: flags.criteria, Constraints: flags.constraints, Labels: flags.labels, Kind: flags.kind}
	return request, nil
}

// resolveProject is the project named by ID or repository path; empty is
// the repository holding the current directory. It reads the projects
// read-only, beside the engine the command opened.
func (cmd workflowCommand) resolveProject(ctx context.Context, value string) (pkgengine.ProjectID, error) {
	store, err := cmd.readStore()
	if err != nil {
		return "", fmt.Errorf("read the projects: %w", err)
	}
	defer func() { _ = store.Close() }()
	projects, err := store.Projects(ctx)
	if err != nil {
		return "", fmt.Errorf("read the projects: %w", err)
	}
	for _, project := range projects {
		if value != "" && project.ID == value && project.RemovedAt.IsZero() {
			return pkgengine.ProjectID(project.ID), nil
		}
	}
	path := value
	if path == "" {
		if path, err = os.Getwd(); err != nil {
			return "", fmt.Errorf("find the current directory: %w", err)
		}
	}
	path = canonicalPath(path)
	var best storage.Project
	for _, project := range projects {
		if !project.RemovedAt.IsZero() {
			continue
		}
		repository := canonicalPath(project.Repository)
		if (path == repository || strings.HasPrefix(path, repository+string(filepath.Separator))) && len(repository) > len(best.Repository) {
			best = project
			best.Repository = repository
		}
	}
	if best.ID == "" {
		return "", usageError{err: fmt.Errorf("no project is %q or holds it: name one with --project, or add the repository in Inkuna first", value)}
	}
	return pkgengine.ProjectID(best.ID), nil
}

// canonicalPath is path absolute, with its links resolved where it exists.
func canonicalPath(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path)
}

// closeEngine closes the engine the command opened, which waits for every
// process it started.
func closeEngine(streams *workflowStreams, local *pkgengine.Local) {
	if err := local.Close(context.Background()); err != nil {
		_ = streams.diagnostic("inkunactl: close the engine: %v", err)
	}
}

// runWorkflowPlan plans a task, or a rerun of a stopped run, without
// starting it. It exits 0 with the plan, whose ID and digest approve names.
func (cmd workflowCommand) runWorkflowPlan(args []string) error {
	const command = "workflow plan"
	var task taskFlags
	var operationID string
	var timeout time.Duration
	parsed, err := cmd.parse(command, workflowPlanUsage, args, false, func(set *flag.FlagSet) {
		task.define(set)
		defineTimeout(set, &timeout)
		set.StringVar(&operationID, "operation-id", "", "the key of this invocation's operation IDs, so a retry sends the same requests")
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	if err := task.check(parsed.args); err != nil {
		return streams.fail(command, err)
	}
	if err := positiveTimeouts(parsed.set, map[string]time.Duration{"timeout": timeout}); err != nil {
		return streams.fail(command, err)
	}
	ctx := context.Background()
	stop := cmd.listen(streams, timeout)
	defer stop.release()
	local, err := stop.open(cmd)
	if err != nil {
		return streams.fail(command, err)
	}
	defer closeEngine(streams, local)
	request, err := cmd.planRequest(ctx, local, task, parsed.args, pkgengine.OperationID(operationKey(operationID)+":plan"))
	if err != nil {
		return streams.fail(command, err)
	}
	plan, err := local.Plan(stop.ctx, request)
	if err != nil {
		return streams.fail(command, stop.because(err))
	}
	if streams.mode == outputHuman {
		_ = streams.diagnostic("approve it with:\n  inkunactl workflow approve --plan %s --digest %s", plan.ID, plan.Digest)
	}
	return reportResult(streams, workflowOK(command, plan))
}

// runWorkflowApprove approves a plan at the digest the caller saw, or
// answers a run's review gate and follows the run from there.
func (cmd workflowCommand) runWorkflowApprove(args []string) error {
	const command = "workflow approve"
	var plan, digest, run, decision, stage, changes, to string
	var round int
	var approve bool
	var drive driveFlags
	parsed, err := cmd.parse(command, workflowApproveUsage, args, true, func(set *flag.FlagSet) {
		set.StringVar(&plan, "plan", "", "the plan to approve")
		set.StringVar(&digest, "digest", "", "the plan's digest as you saw it")
		set.StringVar(&run, "run", "", "the run whose review gate to answer")
		set.StringVar(&decision, "decision", "", "the review decision as you saw it")
		set.StringVar(&stage, "stage", "", "the review gate's stage")
		set.IntVar(&round, "round", 0, "the round the review was asked in")
		set.BoolVar(&approve, "approve", false, "approve the review")
		set.StringVar(&changes, "request-changes", "", "send the changes to make back instead")
		set.StringVar(&to, "to", "", "the stage to make the changes (default: the review's own target)")
		drive.define(set)
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	planForm := plan != "" || digest != ""
	gateForm := run != "" || decision != "" || stage != "" || round != 0 || approve || changes != "" || to != ""
	switch {
	case len(parsed.args) != 0, planForm == gateForm:
		return streams.fail(command, usageError{err: errors.New(workflowApproveUsage)})
	case planForm && (plan == "" || digest == ""):
		return streams.fail(command, usageError{err: errors.New("--plan and --digest name the plan version you approve: give both")})
	case planForm && streams.mode == outputJSONL:
		return streams.fail(command, usageError{err: errors.New("--jsonl streams a run's events: approving a plan starts no run")})
	case gateForm && (run == "" || decision == "" || stage == "" || round < 1):
		return streams.fail(command, usageError{err: errors.New("--run, --decision, --stage, and --round name the review as you saw it: give all four")})
	case gateForm && approve == (changes != ""):
		return streams.fail(command, usageError{err: errors.New("give exactly one of --approve and --request-changes")})
	case gateForm && to != "" && changes == "":
		return streams.fail(command, usageError{err: errors.New("--to names the stage to make the changes --request-changes sends")})
	}
	options, err := cmd.driveOptions(drive, parsed)
	if err != nil {
		return streams.fail(command, err)
	}
	ctx := context.Background()
	stop := cmd.listen(streams, drive.timeout)
	defer stop.release()
	options.stopper = stop
	local, err := stop.open(cmd)
	if err != nil {
		return streams.fail(command, err)
	}
	defer closeEngine(streams, local)

	if err := stop.stopped(); err != nil {
		return streams.fail(command, err)
	}
	if planForm {
		approval, err := local.Approve(stop.ctx, pkgengine.ApproveRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: pkgengine.OperationID(options.key + ":approve"), Plan: pkgengine.PlanID(plan), Digest: digest})
		if err != nil {
			return streams.fail(command, stop.because(err))
		}
		if streams.mode == outputHuman {
			// A rerun plan's approval starts only with the round its run
			// stopped in, which the hint names.
			round := 0
			stopped, err := cmd.stoppedRunOf(ctx, string(approval.ID))
			if err == nil && stopped != "" {
				if run, err := local.Run(ctx, stopped); err == nil {
					round = run.Round
				}
			}
			_ = streams.diagnostic("start it with:\n  inkunactl workflow run --approval %s%s", approval.ID, rerunFlags(round, false))
			if round > 0 {
				_ = streams.diagnostic("or add --start-over to start a new run rather than resume run %s", stopped)
			}
		}
		return reportResult(streams, workflowOK(command, approval))
	}

	before, err := local.Run(ctx, pkgengine.RunID(run))
	if err != nil {
		return streams.fail(command, err)
	}
	review := &pkgengine.Review{Approve: true}
	if changes != "" {
		if to == "" {
			decisions, err := local.Decisions(ctx, pkgengine.DecisionQuery{Run: before.ID})
			if err != nil {
				return streams.fail(command, err)
			}
			for _, asked := range decisions {
				if asked.ID == pkgengine.DecisionID(decision) {
					to = asked.Target
				}
			}
			if to == "" {
				return streams.fail(command, usageError{err: errors.New("this review can only be approved, or names no stage to send changes to: give --to STAGE")})
			}
		}
		review = &pkgengine.Review{Changes: []pkgengine.ReviewChange{{Stage: to, Text: changes}}}
	}
	d := cmd.newDriver(command, streams, local, options)
	request := pkgengine.DecideRequest{
		SchemaVersion: pkgengine.SchemaVersion, OperationID: d.operation("decide:" + decision),
		Decision: pkgengine.DecisionID(decision), Run: before.ID, Stage: stage, Round: round, Review: review,
	}
	if err := stop.stopped(); err != nil {
		return streams.fail(command, err)
	}
	if _, err := local.Decide(stop.ctx, request); err != nil {
		return streams.fail(command, stop.because(err))
	}
	// The answered gate is not asked again when its waiting event is read.
	d.asked[request.Decision] = true
	return d.follow(ctx, before, before.LastEvent)
}

// runWorkflowRun starts a run from an approval, or from a plan version the
// caller saw, or plans a task and, with a terminal, asks to approve it. It
// follows the run until it ends or pauses at a review gate.
func (cmd workflowCommand) runWorkflowRun(args []string) error {
	const command = "workflow run"
	var task taskFlags
	var approvalID, plan, digest string
	var round int
	var startOver, dryRun bool
	var drive driveFlags
	parsed, err := cmd.parse(command, workflowRunUsage, args, true, func(set *flag.FlagSet) {
		task.define(set)
		set.BoolVar(&dryRun, "dry-run", false, "plan the task and print the plan, saving neither and starting nothing; planning's model calls are made and paid for")
		set.StringVar(&approvalID, "approval", "", "start from this pending approval")
		set.StringVar(&plan, "plan", "", "approve and start this plan")
		set.StringVar(&digest, "digest", "", "the plan's digest as you saw it")
		set.IntVar(&round, "round", 0, "for a plan made with plan --from, the round the run stopped in")
		set.BoolVar(&startOver, "start-over", false, "for a plan made with plan --from, start a new run rather than resume the stopped one")
		drive.define(set)
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	if dryRun {
		return cmd.runWorkflowDryRun(command, parsed, task, drive.timeout)
	}
	fromPlan := plan != "" || digest != ""
	describesTask := len(parsed.args) > 0 || task.from != ""
	switch {
	case btoi(approvalID != "")+btoi(fromPlan)+btoi(describesTask) != 1:
		return streams.fail(command, usageError{err: errors.New(workflowRunUsage)})
	case fromPlan && (plan == "" || digest == ""):
		return streams.fail(command, usageError{err: errors.New("--plan and --digest name the plan version you approve: give both")})
	case startOver && round < 1:
		return streams.fail(command, usageError{err: errors.New("--start-over goes with --round, the round the run stopped in")})
	case task.from != "" && round < 1:
		// The round is the one the caller saw the run stop in, never read
		// now: a retry under the same --operation-id must send the same
		// Start, though the resumed run has moved to its next round.
		return streams.fail(command, usageError{err: errors.New("--from goes with --round, the round you saw the run stop in")})
	}
	if !describesTask {
		for _, name := range taskFlagNames {
			if parsed.set[name] {
				return streams.fail(command, usageError{err: fmt.Errorf("--%s describes a task to plan: --approval and --plan start a plan already made, which it would not change", name)})
			}
		}
	}
	if describesTask {
		if err := task.check(parsed.args); err != nil {
			return streams.fail(command, err)
		}
	}
	options, err := cmd.driveOptions(drive, parsed)
	if err != nil {
		return streams.fail(command, err)
	}
	ctx := context.Background()
	stop := cmd.listen(streams, drive.timeout)
	defer stop.release()
	options.stopper = stop
	local, err := stop.open(cmd)
	if err != nil {
		return streams.fail(command, err)
	}
	defer closeEngine(streams, local)
	d := cmd.newDriver(command, streams, local, options)

	if describesTask {
		request, err := cmd.planRequest(ctx, local, task, parsed.args, d.operation("plan"))
		if err != nil {
			return streams.fail(command, err)
		}
		planned, err := local.Plan(stop.ctx, request)
		if err != nil {
			return streams.fail(command, stop.because(err))
		}
		approved := false
		if options.interactive {
			_ = streams.diagnostic("%s", strings.TrimRight(describePlan(planned), "\n"))
			if approved, err = d.prompt.confirm("approve this plan and start it?", stop.stopping); err != nil && !errors.Is(err, errNoAnswer) {
				return streams.fail(command, err)
			}
		}
		if !approved || stop.why() != notStopped {
			_ = streams.diagnostic("inkunactl: plan %s is not approved; run it with:\n  inkunactl workflow run --plan %s --digest %s%s", planned.ID, planned.ID, planned.Digest, rerunFlags(round, startOver))
			if stop.why() == stoppedBySignal {
				result := workflowFromError(command, stop.stopped())
				result.Result = planned
				return reportResult(streams, result)
			}
			// The plan is saved, so a limit that expired leaves it waiting
			// for its approval, as an answer of no does.
			return reportResult(streams, workflowPausedPlan(command, planned))
		}
		plan, digest = string(planned.ID), planned.Digest
	}
	if err := stop.stopped(); err != nil {
		return streams.fail(command, err)
	}
	if approvalID == "" {
		approval, err := local.Approve(stop.ctx, pkgengine.ApproveRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: d.operation("approve"), Plan: pkgengine.PlanID(plan), Digest: digest})
		if err != nil {
			return streams.fail(command, stop.because(err))
		}
		approvalID = string(approval.ID)
	}
	start := pkgengine.StartRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: d.operation("start"), Approval: pkgengine.ApprovalID(approvalID)}
	if round > 0 {
		start.Resume = &pkgengine.ResumeFrom{Round: round, StartOver: startOver}
	}
	// A run resumed in place goes on from its last event, read before Start
	// sets it going so no event of the resumed round is missed; a new run is
	// followed from its first.
	var after pkgengine.Cursor
	if start.Resume != nil && !startOver {
		stopped, err := cmd.stoppedRunOf(ctx, approvalID)
		if err != nil {
			return streams.fail(command, err)
		}
		if stopped != "" {
			before, err := local.Run(ctx, stopped)
			if err != nil {
				return streams.fail(command, err)
			}
			after = before.LastEvent
		}
	}
	if err := stop.stopped(); err != nil {
		return streams.fail(command, err)
	}
	run, err := local.Start(stop.ctx, start)
	if err != nil {
		return streams.fail(command, stop.because(err))
	}
	d.announce = true
	return d.follow(ctx, run, after)
}

// dryRunFlags are the flags of workflow run a dry run takes: what describes
// the task, where the result goes, and the limit on planning.
var dryRunFlags = []string{"dry-run", "json", "project", "title", "kind", "criterion", "constraint", "label", "rule", "restaff", "timeout", "non-interactive"}

// runWorkflowDryRun plans a task as workflow run would and prints the plan,
// saving neither and starting nothing.
func (cmd workflowCommand) runWorkflowDryRun(command string, parsed parsedArgs, task taskFlags, timeout time.Duration) error {
	streams := parsed.streams
	// Every other flag is about a run or a stored plan, and would be
	// ignored here while it looked obeyed.
	given := slices.Sorted(maps.Keys(parsed.set))
	for _, name := range given {
		if !slices.Contains(dryRunFlags, name) {
			return streams.fail(command, usageError{err: fmt.Errorf("--%s does not go with --dry-run, which plans a new task and starts nothing\n%s", name, workflowDryRunUsage)})
		}
	}
	if len(parsed.args) == 0 {
		return streams.fail(command, usageError{err: errors.New(workflowDryRunUsage)})
	}
	if err := task.check(parsed.args); err != nil {
		return streams.fail(command, err)
	}
	if err := positiveTimeouts(parsed.set, map[string]time.Duration{"timeout": timeout}); err != nil {
		return streams.fail(command, err)
	}
	stop := cmd.listen(streams, timeout)
	defer stop.release()
	local, err := stop.open(cmd)
	if err != nil {
		return streams.fail(command, err)
	}
	defer closeEngine(streams, local)
	request, err := cmd.planRequest(context.Background(), local, task, parsed.args, "")
	if err != nil {
		return streams.fail(command, err)
	}
	planned, err := local.DryRun(stop.ctx, request)
	if err != nil {
		return streams.fail(command, stop.because(err))
	}
	return reportResult(streams, workflowOK(command, planned))
}

// announceRun says on stderr which run started, and under what
// configuration, before anything else about it: a caller that is killed
// later still knows what to look for.
func announceRun(streams *workflowStreams, run pkgengine.Run) {
	configuration := "its configuration could not be read"
	if run.ConfigurationHash != "" {
		configuration = "configuration " + run.ConfigurationHash
	}
	_ = streams.diagnostic("inkunactl: run %s started, round %d (%s)", run.ID, run.Round, configuration)
}

// stoppedRunOf is the stopped run an approval of a rerun plan resumes in
// place, read from the database beside the engine, which records the
// approval before it returns it. It is "" for an approval it cannot find or
// of any other plan: Start then refuses it, or follow's first look at what
// the run waits on covers what the cursor skips.
func (cmd workflowCommand) stoppedRunOf(ctx context.Context, approvalID string) (pkgengine.RunID, error) {
	store, err := cmd.readStore()
	if err != nil {
		return "", err
	}
	defer func() { _ = store.Close() }()
	approved, err := store.Approval(ctx, approvalID)
	if err != nil || approved.RerunPlan == "" {
		return "", nil
	}
	rerun, err := store.RerunPlan(ctx, approved.RerunPlan)
	if err != nil {
		return "", nil
	}
	return pkgengine.RunID(rerun.Run), nil
}

// readStore opens the data directory's database read-only, beside the
// engine the command opened.
func (cmd workflowCommand) readStore() (*storage.Store, error) {
	dataDir := cmd.dataDir
	if dataDir == "" {
		configuration, err := config.Load()
		if err != nil {
			return nil, fmt.Errorf("load configuration: %w", err)
		}
		dataDir = configuration.DataDir
	}
	store, err := storage.OpenReadOnly(filepath.Join(dataDir, "inkuna.db"))
	if err != nil {
		return nil, fmt.Errorf("read the database: %w", err)
	}
	return store, nil
}

// runWorkflowResume resumes a stopped run where it stopped, in the round
// the caller saw it stop in, and follows it.
func (cmd workflowCommand) runWorkflowResume(args []string) error {
	const command = "workflow resume"
	var round int
	var discard bool
	var changes stringList
	var drive driveFlags
	parsed, err := cmd.parse(command, workflowResumeUsage, args, true, func(set *flag.FlagSet) {
		set.IntVar(&round, "round", 0, "the round the run stopped in, as you saw it")
		set.BoolVar(&discard, "discard", false, "throw away what is uncommitted in the run's workspace first")
		set.Var(&changes, "change", "with --discard, a path you saw uncommitted (repeatable)")
		drive.define(set)
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	switch {
	case len(parsed.args) != 1 || round < 1:
		return streams.fail(command, usageError{err: errors.New(workflowResumeUsage)})
	case len(changes) > 0 && !discard:
		return streams.fail(command, usageError{err: errors.New("--change names what --discard throws away")})
	}
	options, err := cmd.driveOptions(drive, parsed)
	if err != nil {
		return streams.fail(command, err)
	}
	ctx := context.Background()
	stop := cmd.listen(streams, drive.timeout)
	defer stop.release()
	options.stopper = stop
	local, err := stop.open(cmd)
	if err != nil {
		return streams.fail(command, err)
	}
	defer closeEngine(streams, local)
	before, err := local.Run(ctx, pkgengine.RunID(parsed.args[0]))
	if err != nil {
		return streams.fail(command, err)
	}
	d := cmd.newDriver(command, streams, local, options)
	if err := stop.stopped(); err != nil {
		return streams.fail(command, err)
	}
	run, err := local.Resume(stop.ctx, pkgengine.ResumeRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: d.operation("resume"), Run: before.ID, Round: round, Discard: discard, Changes: changes})
	if err != nil {
		return streams.fail(command, stop.because(err))
	}
	d.announce = true
	return d.follow(ctx, run, before.LastEvent)
}

// runWorkflowCancel cancels a run that no process is driving: one paused
// at its review gate, or one a crash left, which opening the engine marks
// interrupted. It exits 0 with the run once it is cancelled.
func (cmd workflowCommand) runWorkflowCancel(args []string) error {
	const command = "workflow cancel"
	var operationID string
	var timeout time.Duration
	parsed, err := cmd.parse(command, workflowCancelUsage, args, false, func(set *flag.FlagSet) {
		defineTimeout(set, &timeout)
		set.StringVar(&operationID, "operation-id", "", "the key of this invocation's operation IDs, so a retry sends the same requests")
	})
	if err != nil {
		return err
	}
	streams := parsed.streams
	if len(parsed.args) != 1 {
		return streams.fail(command, usageError{err: errors.New(workflowCancelUsage)})
	}
	if err := positiveTimeouts(parsed.set, map[string]time.Duration{"timeout": timeout}); err != nil {
		return streams.fail(command, err)
	}
	stop := cmd.listen(streams, timeout)
	defer stop.release()
	local, err := stop.open(cmd)
	if err != nil {
		return streams.fail(command, err)
	}
	defer closeEngine(streams, local)
	if err := stop.stopped(); err != nil {
		return streams.fail(command, err)
	}
	run, err := local.Cancel(stop.ctx, pkgengine.CancelRequest{SchemaVersion: pkgengine.SchemaVersion, OperationID: pkgengine.OperationID(operationKey(operationID) + ":cancel"), Run: pkgengine.RunID(parsed.args[0])})
	if err != nil {
		return streams.fail(command, stop.because(err))
	}
	return reportResult(streams, workflowOK(command, run))
}

// rerunFlags are the flags a continuation command needs to start a rerun
// plan from round, or none for any other plan (round 0).
func rerunFlags(round int, startOver bool) string {
	if round < 1 {
		return ""
	}
	flags := fmt.Sprintf(" --round %d", round)
	if startOver {
		flags += " --start-over"
	}
	return flags
}

func btoi(value bool) int {
	if value {
		return 1
	}
	return 0
}
