package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// signedInCLIs is a machine with Claude Code, Codex, and Copilot, where
// those named are signed in; Copilot cannot say, so it is there only when
// named.
type signedInCLIs struct {
	names string
	asked atomic.Int32
}

func (machine *signedInCLIs) LookPath(name string) (string, error) {
	if name == "claude" || name == "codex" || name == "copilot" && strings.Contains(machine.names, name) {
		return name, nil
	}
	return "", errors.New("not found")
}

func (machine *signedInCLIs) Output(_ context.Context, path string, args ...string) ([]byte, error) {
	machine.asked.Add(1)
	in := strings.Contains(machine.names, path)
	switch {
	case args[0] == "--version":
		return []byte(path + " 1.2.3"), nil
	case path == "claude" && in:
		return []byte(`{"loggedIn": true}`), nil
	case in:
		return []byte("Logged in"), nil
	}
	return []byte("Not logged in"), errors.New("exit status 1")
}

func TestAProjectTakesARuntimeThatIsSignedIn(t *testing.T) {
	t.Setenv(config.EnvDataDir, t.TempDir())
	for _, test := range []struct {
		name, signedIn string
		configured     domain.Runtime
		given          string
		want           domain.Runtime
		refused        string
	}{
		{name: "one", signedIn: "codex", want: domain.RuntimeCodex},
		{name: "several", signedIn: "copilot codex claude", want: domain.RuntimeClaude},
		{name: "one that cannot say, last", signedIn: "copilot codex", want: domain.RuntimeCodex},
		{name: "none", refused: "Codex CLI: sign in with codex login"},
		{name: "none, and the person chose", given: "codex", want: domain.RuntimeCodex},
		{name: "the person chose another", signedIn: "claude", given: "codex", want: domain.RuntimeCodex},
		{name: "the orchestrator's is set", signedIn: "claude", configured: domain.RuntimeCodex, want: domain.RuntimeCodex},
		{name: "the orchestrator's is set and signed out", configured: domain.RuntimeCodex, want: domain.RuntimeCodex},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
			machine := &signedInCLIs{names: test.signedIn}
			service.probe = machine
			service.config.Orchestrator.Runtime, service.config.File.Orchestrator.Runtime = test.configured, test.configured
			choice, err := RuntimeChoiceOf(context.Background(), service)
			if err != nil {
				t.Fatal(err)
			}
			if test.given == "" && (choice.Runtime != test.want || !strings.Contains(choice.Help, test.refused)) {
				t.Fatalf("the form is offered %+v, want %q", choice, test.want)
			}
			project, err := service.AddProject("", branchingRepository(t, ""), test.given)
			if test.refused != "" {
				if err == nil || !strings.Contains(err.Error(), test.refused) || len(savedRepositories(t, service)) != 0 {
					t.Fatalf("with none signed in: %+v %v", project, err)
				}
				return
			}
			if err != nil || project.DefaultRuntime != test.want {
				t.Fatalf("connected on %q (%v), want %q", project.DefaultRuntime, err, test.want)
			}
			if saved := service.config.File.Orchestrator.Runtime; saved != test.configured {
				t.Fatalf("connecting wrote the orchestrator runtime %q, want %q as it was", saved, test.configured)
			}
			if test.configured != "" && machine.asked.Load() != 0 {
				t.Fatal("the CLIs were asked though a runtime is set")
			}
		})
	}
}

// An entry that names no runtime is chosen one when its project is created,
// and keeps it: the CLIs are not asked again each time the file is applied.
func TestAnEntryWithoutARuntimeIsChosenOneOnce(t *testing.T) {
	t.Parallel()
	for signedIn, want := range map[string]domain.Runtime{"codex": domain.RuntimeCodex, "": domain.RuntimeClaude} {
		service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
		machine := &signedInCLIs{names: signedIn}
		service.probe = machine
		service.config.Orchestrator.Runtime = ""
		file := service.config.File
		file.Repositories = []config.RepositoryConfig{{Name: "listed", Path: branchingRepository(t, "")}}
		runtime := func() domain.Runtime {
			t.Helper()
			if _, err := service.reconcileProjects(context.Background(), file); err != nil {
				t.Fatal(err)
			}
			project, err := service.projectAt(context.Background(), file.Repositories[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			return project.DefaultRuntime
		}
		if got := runtime(); got != want {
			t.Fatalf("with %q signed in the project took %q, want %q", signedIn, got, want)
		}
		asked := machine.asked.Load()
		machine.names = "claude codex"
		if got := runtime(); got != want || machine.asked.Load() != asked {
			t.Fatalf("applied again it is %q after %d more questions, want %q and none", got, machine.asked.Load()-asked, want)
		}
		service.config.Orchestrator.Runtime = domain.RuntimeCopilot
		if got := runtime(); got != domain.RuntimeCopilot {
			t.Fatalf("with an orchestrator runtime set it is %q", got)
		}
	}
}

func TestDoctorSaysWhichRuntimeIsAutomatic(t *testing.T) {
	t.Parallel()
	service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
	service.config.Orchestrator = config.OrchestratorConfig{Model: "a-model"}
	for signedIn, want := range map[string]HealthCheck{
		"codex": {Status: "ready", Detail: "a new project takes codex; the model a-model is not used"},
		"":      {Status: "missing", Detail: "No provider CLI is signed in."},
	} {
		service.probe = &signedInCLIs{names: signedIn}
		for _, check := range Doctor(service) {
			if check.Name == "Orchestrator" && (check.Status != want.Status || !strings.Contains(check.Detail, want.Detail)) {
				t.Errorf("with %q signed in: %+v, want %+v", signedIn, check, want)
			}
		}
	}
}

// The form can ask for a runtime while Settings saves, so the choice reads
// one configuration, under the lock a save holds. The race detector is what
// fails this when it does not.
func TestARuntimeIsChosenWhileTheConfigurationIsSaved(t *testing.T) {
	service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
	service.config.Orchestrator.Runtime = ""
	configuration := service.config
	// This machine as it is probed, with no CLI on it to run.
	t.Setenv("PATH", t.TempDir())
	saved := make(chan struct{})
	go func() {
		defer close(saved)
		for range 50 {
			service.configMu.Lock()
			service.applyConfig(configuration)
			service.configMu.Unlock()
		}
	}()
	for range 50 {
		if choice, err := RuntimeChoiceOf(context.Background(), service); err != nil || choice.Runtime != "" || choice.Help == "" {
			t.Errorf("with no CLI installed the choice is %+v %v", choice, err)
			break
		}
	}
	<-saved
}

// A project keeps the runtime it was chosen only while inkuna.yaml declares
// it: one taken out of the file would refuse every plan of the project.
func TestAProjectWhoseRuntimeIsGoneIsChosenAnother(t *testing.T) {
	t.Parallel()
	for signedIn, want := range map[string]domain.Runtime{"codex": domain.RuntimeCodex, "": domain.RuntimeClaude} {
		service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
		service.probe = &signedInCLIs{names: signedIn}
		file := service.config.File
		file.Repositories = []config.RepositoryConfig{{Name: "listed", Path: branchingRepository(t, "")}}
		runtime := func() domain.Runtime {
			t.Helper()
			if _, err := service.reconcileProjects(context.Background(), file); err != nil {
				t.Fatal(err)
			}
			project, err := service.projectAt(context.Background(), file.Repositories[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			return project.DefaultRuntime
		}
		service.runtimes["custom"] = &fakeruntime.Runtime{}
		service.config.Orchestrator.Runtime = "custom"
		if got := runtime(); got != "custom" {
			t.Fatalf("with an orchestrator runtime set it is %q", got)
		}
		service.config.Orchestrator.Runtime = ""
		if got := runtime(); got != "custom" {
			t.Fatalf("while it is declared the project keeps it, not %q", got)
		}
		delete(service.runtimes, "custom")
		if got := runtime(); got != want {
			t.Fatalf("with its runtime gone and %q signed in the project is on %q, want %q", signedIn, got, want)
		}
	}
}
