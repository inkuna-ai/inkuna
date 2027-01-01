// Package fixture runs whole workflows offline: Inkuna's service, started
// the way the desktop starts it, on a data directory of the test's own, with
// a git repository to plan for, a fake runtime that answers every stage as
// the test scripts it, and a fake clock that stamps every record. A fixture
// can restart the service, or crash it and start it again, on the same
// directory, so a test sees what a person's Inkuna recovers.
//
// The package builds on fakeclock and fakeruntime. Tests that use it live
// outside package app, which it imports.
package fixture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/plandoc"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// FanOutRules is the rule a fixture plans implementation tasks with unless
// told otherwise. One stage writes the change; two read-only stages review
// it at once, fanning out from it; a review gate joins them and waits for a
// person; and a last stage writes after the gate. A rule ends with an
// approval, which, not being a review gate, the plan's approval approves.
const FanOutRules = `version: 1
rules:
  - name: fan-out
    when:
      kind: [implementation]
    then:
      stages:
        - id: implement
          title: Implement
          kind: agent
          agent: auto
          permission: worktree-write
        - id: security
          title: Security review
          kind: agent
          agent: auto
          permission: read-only
          dependsOn: [implement]
        - id: tests
          title: Test review
          kind: agent
          agent: auto
          permission: read-only
          dependsOn: [implement]
        - id: approval
          kind: approval
          review: true
          dependsOn: [security, tests]
        - id: document
          title: Document
          kind: agent
          agent: auto
          permission: worktree-write
          dependsOn: [approval]
        - id: done
          kind: approval
          dependsOn: [document]
`

// Options change what New sets up.
type Options struct {
	// Rules is the repository's .inkuna/rules.yaml; empty is FanOutRules.
	Rules string
	// Files are more files to commit in the repository, path to content.
	Files map[string]string
	// Orchestrated plans with the orchestrator, whose calls the fake
	// runtime answers as scripted (On "orchestrator", "title", and
	// "branching", as fakeruntime.PlanningCalls names them).
	// Without it planning takes the deterministic fallback and makes no
	// call, so a run's records hold only its stages' calls.
	Orchestrated bool
}

// Fixture is one offline Inkuna and the repository it works on.
type Fixture struct {
	t testing.TB
	// DataDir is the service's data directory, the test's own.
	DataDir string
	// Repository is the git repository the project is, on main.
	Repository string
	// ProjectID is the project the repository was added as.
	ProjectID string
	// Clock stamps everything the service, its store, and its bus record.
	Clock *fakeclock.Clock
	// Runtime answers every runtime's calls, Codex's and Claude's alike.
	Runtime *fakeruntime.Runtime
	// Service is the running service. Restart and Crash replace it.
	Service *app.Service

	orchestrated bool
}

// New sets up a repository and a data directory, starts the service on
// them, and adds the repository as a project. The service shuts down when
// the test ends.
func New(t testing.TB, options Options) *Fixture {
	t.Helper()
	clock := fakeclock.New()
	fixture := &Fixture{
		t:          t,
		DataDir:    t.TempDir(),
		Repository: filepath.Join(t.TempDir(), "repository"),
		Clock:      clock,
		Runtime:    fakeruntime.New(clock),

		orchestrated: options.Orchestrated,
	}
	rules := options.Rules
	if rules == "" {
		rules = FanOutRules
	}
	files := map[string]string{"README.md": "# Fixture\n", ".inkuna/rules.yaml": rules}
	for path, content := range options.Files {
		files[path] = content
	}
	if err := commitRepository(fixture.Repository, files); err != nil {
		t.Fatalf("fixture: set up the repository: %v", err)
	}
	fixture.open()
	project, err := app.AddProjectOf(context.Background(), fixture.Service, "Fixture", fixture.Repository, string(domain.RuntimeCodex))
	if err != nil {
		t.Fatalf("fixture: add the project: %v", err)
	}
	fixture.ProjectID = project.ID
	t.Cleanup(func() {
		if fixture.Service != nil {
			app.Shutdown(fixture.Service)
		}
	})
	return fixture
}

// open starts a service on the data directory, as the desktop does: it
// takes the directory's lock, ends workers a crash left running, opens the
// store, and marks the runs that were live interrupted.
func (fixture *Fixture) open() {
	fixture.t.Helper()
	options, err := fixture.AppOptions()
	if err != nil {
		fixture.t.Fatalf("fixture: configure: %v", err)
	}
	service, err := app.New(fixture.DataDir, extension.Product{}, nil, options...)
	if err != nil {
		fixture.t.Fatalf("fixture: build the service: %v", err)
	}
	if err := app.Startup(service); err != nil {
		fixture.t.Fatalf("fixture: start the service: %v", err)
	}
	fixture.Service = service
}

// AppOptions are what a service on the fixture's data directory is built
// with: the fixture's clock and runtimes, the directory's configuration as
// last saved, no keychain, and no environment. A test that opens engines of
// its own on the directory, as inkunactl opens one per command, builds each
// with these once Stop has freed the directory.
func (fixture *Fixture) AppOptions() ([]app.Option, error) {
	configuration, err := fixture.configuration()
	if err != nil {
		return nil, err
	}
	runtimes := map[domain.Runtime]agentruntime.AgentRuntime{domain.RuntimeCodex: fixture.Runtime, domain.RuntimeClaude: fixture.Runtime}
	return []app.Option{
		app.WithClock(fixture.Clock), app.WithRuntimes(runtimes), app.WithConfiguration(configuration),
		// No keychain and no environment: no key or setting the person has
		// is read, so nothing they set changes the run, and no call
		// leaves the machine.
		app.WithSecrets(secrets.NewMemory()), app.WithEnvironment(noEnvironment),
		// Nor are the CLIs on it asked whether they are signed in.
		app.WithProbe(noPrograms{}),
	}, nil
}

// configuration is the data directory's inkuna.yaml, as the service last
// saved it, or the defaults before it has saved one. It is never the file
// INKUNA_CONFIG names, which is a person's own, and no variable in the
// environment overrides it.
func (fixture *Fixture) configuration() (config.Config, error) {
	path := filepath.Join(fixture.DataDir, "inkuna.yaml")
	file, exists, err := config.ReadFile(path)
	if err != nil {
		return config.Config{}, err
	}
	if !exists {
		file = config.DefaultFile()
		file.Orchestrator.Disabled = !fixture.orchestrated
	}
	return config.FromFileIn(noEnvironment, fixture.DataDir, path, exists, file)
}

// noPrograms is a machine with nothing Inkuna looks for installed.
type noPrograms struct{}

func (noPrograms) LookPath(string) (string, error) { return "", exec.ErrNotFound }

func (noPrograms) Output(context.Context, string, ...string) ([]byte, error) {
	return nil, exec.ErrNotFound
}

// noEnvironment is an environment with no variables set.
func noEnvironment(string) string { return "" }

// Restart quits the service as a person quitting Inkuna would, which
// cancels its live runs, and starts it again on the same data directory.
func (fixture *Fixture) Restart() {
	fixture.t.Helper()
	fixture.Stop()
	fixture.open()
}

// Stop quits the service as a person quitting Inkuna would, and leaves the
// data directory free for an engine the test opens itself. Restart starts
// the fixture's own service again. Stopping a stopped fixture does nothing.
func (fixture *Fixture) Stop() {
	if fixture.Service != nil {
		app.Shutdown(fixture.Service)
		fixture.Service = nil
	}
}

// Crash ends the service as a crash would, leaving its live runs as they
// were last stored (app.Abandon), and starts it again on the same data
// directory, which marks them interrupted.
func (fixture *Fixture) Crash() {
	fixture.t.Helper()
	app.Abandon(fixture.Service)
	fixture.Service = nil
	fixture.open()
}

// Plan plans an implementation task with objective under the project.
func (fixture *Fixture) Plan(objective string) app.WorkflowPlanView {
	fixture.t.Helper()
	plan, err := app.EnginePlan(context.Background(), fixture.Service, app.WorkflowRequestView{ProjectID: fixture.ProjectID, Objective: objective, Kind: domain.TaskImplementation})
	if err != nil {
		fixture.t.Fatalf("fixture: plan %q: %v", objective, err)
	}
	return plan
}

// Start approves plan as it was planned and starts its run, as the
// desktop's Approve & run does through the engine.
func (fixture *Fixture) Start(plan app.WorkflowPlanView) app.WorkflowRunView {
	fixture.t.Helper()
	ctx := context.Background()
	digest, err := plandoc.Digest(plan.Task, plan.Workflow)
	if err != nil {
		fixture.t.Fatalf("fixture: digest the plan: %v", err)
	}
	given, err := app.EngineApprove(ctx, fixture.Service, plan.Workflow.ID, digest)
	if err != nil {
		fixture.t.Fatalf("fixture: approve the plan: %v", err)
	}
	run, err := app.EngineStart(ctx, fixture.Service, given.ID, nil)
	if err != nil {
		fixture.t.Fatalf("fixture: start the run: %v", err)
	}
	return run
}

// ApproveReview approves the review the run is paused at in round, as the
// desktop's review bar does through the engine.
func (fixture *Fixture) ApproveReview(runID string, round int) error {
	store, err := app.StoreOf(fixture.Service)
	if err != nil {
		return err
	}
	ctx := context.Background()
	inputs, err := store.InputsWhere(ctx, storage.InputFilter{Run: runID, States: []string{storage.InputPending}})
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if input.Review && input.Round == round {
			return app.EngineReview(ctx, fixture.Service, app.InputAnswer{InputID: input.ID, RunID: runID, StepID: input.StepID, Round: round}, true, nil)
		}
	}
	return fmt.Errorf("fixture: run %s is not paused for review in round %d", runID, round)
}

// RequestChanges sends the run back with what to fix, as the desktop's
// review bar does through the engine.
func (fixture *Fixture) RequestChanges(runID string, request app.FeedbackRequest) error {
	return app.EngineSendBack(context.Background(), fixture.Service, runID, request)
}

// Resume resumes a stopped run, as the desktop's resume bar does through the
// engine.
func (fixture *Fixture) Resume(runID string, request app.ResumeRequest) error {
	return app.EngineResume(context.Background(), fixture.Service, runID, request)
}

// Wait is how long WaitFor waits on the test's own clock. Nothing in a
// fixture waits on a provider, so a run that takes longer is stuck.
const Wait = 30 * time.Second

// WaitFor waits until the run is in state and returns it. It fails the test
// when the run ends in another state or does not get there in Wait.
func (fixture *Fixture) WaitFor(runID, state string) app.WorkflowRunView {
	fixture.t.Helper()
	return fixture.waitUntil(runID, "state "+state, func(run app.WorkflowRunView) (bool, error) {
		if run.State == state {
			return true, nil
		}
		if finished(run.State) {
			return false, fmt.Errorf("the run ended %s, not %s: %s", run.State, state, run.Error)
		}
		return false, nil
	})
}

// WaitForStep waits until the run's step with stepID is in state.
func (fixture *Fixture) WaitForStep(runID, stepID, state string) app.WorkflowRunView {
	fixture.t.Helper()
	return fixture.waitUntil(runID, "step "+stepID+" "+state, func(run app.WorkflowRunView) (bool, error) {
		for _, step := range run.Steps {
			if step.ID == stepID && step.State == state {
				return true, nil
			}
		}
		if finished(run.State) {
			return false, fmt.Errorf("the run ended %s before step %s was %s: %s", run.State, stepID, state, run.Error)
		}
		return false, nil
	})
}

func (fixture *Fixture) waitUntil(runID, what string, done func(app.WorkflowRunView) (bool, error)) app.WorkflowRunView {
	fixture.t.Helper()
	deadline := time.Now().Add(Wait)
	for {
		run, err := app.WorkflowRunOf(fixture.Service, runID)
		if err != nil {
			fixture.t.Fatalf("fixture: read run %s: %v", runID, err)
		}
		ok, err := done(run)
		if err != nil {
			fixture.t.Fatalf("fixture: wait for %s of run %s: %v", what, runID, err)
		}
		if ok {
			return run
		}
		if time.Now().After(deadline) {
			fixture.t.Fatalf("fixture: run %s did not reach %s in %v; it is %s", runID, what, Wait, run.State)
		}
		time.Sleep(time.Millisecond)
	}
}

func finished(state string) bool {
	return state == "completed" || state == "failed" || state == "cancelled" || state == "interrupted"
}

// commitRepository makes a git repository at path on main holding files, in
// one commit.
func commitRepository(path string, files map[string]string) error {
	for name, content := range files {
		file := filepath.Join(path, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			return err
		}
	}
	// The commit's dates are fixed, so the repository has the same commit
	// on every run, and so does every record that names it.
	date := fakeclock.Start.Format(time.RFC3339)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-q", "-m", "Fixture"},
	} {
		command := exec.Command("git", args...)
		command.Dir = path
		command.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
		if output, err := command.CombinedOutput(); err != nil {
			return errors.Join(fmt.Errorf("git %v: %w", args, err), errors.New(string(output)))
		}
	}
	return nil
}
