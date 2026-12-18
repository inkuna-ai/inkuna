package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeclock"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// New's options give a service its clock, its runtimes, its configuration,
// its secrets, and its environment, and each keeps its place when a save
// installs the configuration again.
func TestNewsOptionsAreWhatTheServiceUses(t *testing.T) {
	dataDir := t.TempDir()
	configuration, err := config.FromFile(dataDir, filepath.Join(dataDir, "inkuna.yaml"), false, config.DefaultFile())
	if err != nil {
		t.Fatal(err)
	}
	clock := fakeclock.New()
	given := &fakeruntime.Runtime{Kind: domain.RuntimeClaude}
	environment := map[string]string{"TYPESAFE_API_KEY": "from-the-option", config.EnvMaxTasks: "7"}
	// The process's own environment says otherwise, and must not be read.
	t.Setenv("TYPESAFE_API_KEY", "from-the-process")
	t.Setenv(config.EnvMaxTasks, "3")
	service, err := New(dataDir, extension.Product{}, nil,
		WithClock(clock),
		WithRuntimes(map[domain.Runtime]agentruntime.AgentRuntime{domain.RuntimeClaude: given}),
		WithConfiguration(configuration),
		WithSecrets(secrets.NewMemory()),
		WithEnvironment(func(name string) string { return environment[name] }),
	)
	if err != nil {
		t.Fatal(err)
	}
	// The save below opens the store, and Windows cannot remove the data
	// directory while it is open.
	t.Cleanup(func() { Shutdown(service) })

	if got, want := service.newID("run"), fmt.Sprintf("run-%d", fakeclock.Start.Add(fakeclock.Step).UnixNano()); got != want {
		t.Fatalf("the first ID is %s, want %s from the clock", got, want)
	}
	if service.config.ConfigPath != configuration.ConfigPath {
		t.Fatalf("the service loaded %s, want the configuration given", service.config.ConfigPath)
	}
	check := func(when string) {
		t.Helper()
		if value, source, err := service.secrets.Resolve("TYPESAFE_API_KEY"); err != nil || value != "from-the-option" || source != secrets.SourceEnvironment {
			t.Fatalf("%s, the key resolved to %q from %s (%v), want the option's environment", when, value, source, err)
		}
		if adapter, err := service.runtimeFor(domain.RuntimeClaude); err != nil || adapter != given {
			t.Fatalf("%s, Claude runs on %T (%v), want the runtime given", when, adapter, err)
		}
		if adapter, err := service.runtimeFor(domain.RuntimeCodex); err != nil || adapter == given {
			t.Fatalf("%s, Codex runs on %T (%v), want the one its declaration built", when, adapter, err)
		}
		if slices.Contains(service.built, agentruntime.AgentRuntime(given)) {
			t.Fatalf("%s, Shutdown would close the runtime given, which is its giver's", when)
		}
	}
	check("when built")
	if _, err := service.editConfiguration(func(*config.File) error { return nil }); err != nil {
		t.Fatal(err)
	}
	check("after a save")
	if service.config.MaxTasks != 7 {
		t.Fatalf("after a save the task limit is %d, want the option's environment's 7", service.config.MaxTasks)
	}
}

func TestEventsGoToTheEmitterGiven(t *testing.T) {
	t.Parallel()
	newService := func(opts ...Option) *Service {
		t.Helper()
		dataDir := t.TempDir()
		configuration, err := config.FromFileIn(func(string) string { return "" }, dataDir, filepath.Join(dataDir, "inkuna.yaml"), false, config.DefaultFile())
		if err != nil {
			t.Fatal(err)
		}
		service, err := New(dataDir, extension.Product{}, nil, append([]Option{
			WithConfiguration(configuration), WithSecrets(secrets.NewMemory()), WithEnvironment(func(string) string { return "" }),
		}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { Shutdown(service) })
		return service
	}
	var sent []string
	service := newService(WithEmitter(func(name string, _ any) { sent = append(sent, name) }))
	service.emit("runs:changed", nil)
	if !slices.Equal(sent, []string{"runs:changed"}) {
		t.Fatalf("sent %q, want the event", sent)
	}
	newService().emit("runs:changed", nil)
}

// Work a caller asks for ends when its context does, and when the service
// shuts down.
func TestBoundEndsWithTheCallerOrTheService(t *testing.T) {
	t.Parallel()
	lifetime, shutdown := context.WithCancel(context.Background())
	service := &Service{lifetime: lifetime}
	caller, cancel := context.WithCancel(context.Background())
	bounded, stop := service.bound(caller)
	cancel()
	<-bounded.Done()
	stop()

	bounded, stop = service.bound(context.Background())
	defer stop()
	shutdown()
	<-bounded.Done()
	if !errors.Is(bounded.Err(), context.Canceled) {
		t.Fatalf("after shutdown the bound context is %v, want cancelled", bounded.Err())
	}
}
