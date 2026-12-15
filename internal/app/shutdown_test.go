package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/a2a"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/proc"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
)

// TestQuittingEndsACallMadeOutsideARun starts a call on a declared runtime,
// as planning does, and then saves the runtime again, which replaces its
// adapter. Quitting still ends the call: nothing else would, and its model
// would keep running.
func TestQuittingEndsACallMadeOutsideARun(t *testing.T) {
	t.Setenv(config.EnvDataDir, t.TempDir())
	t.Setenv(config.EnvConfigFile, "")
	repositoryPath := filepath.Join(t.TempDir(), "repository")
	if err := runGit(repositoryPath, "init"); err != nil {
		t.Fatal(err)
	}
	service := workflowTestService(t, repositoryPath, &fakeruntime.Runtime{})
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "slow-cli"), "#!/bin/sh\ncat > /dev/null\necho thinking\nsleep 300\n")
	declaration, err := json.Marshal(config.RuntimeConfig{Label: "Slow CLI", Binary: binary, Stdin: "prompt", Output: "text", ReadOnlyArgs: []string{"--read-only"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveRuntime("slow", string(declaration)); err != nil {
		t.Fatal(err)
	}
	service.runtimesMu.RLock()
	adapter := service.runtimes["slow"]
	service.runtimesMu.RUnlock()

	thinking := make(chan struct{}, 4)
	ended := make(chan error, 1)
	go func() {
		_, err := adapter.Start(context.Background(), agentruntime.RunRequest{
			RunID: "orchestrator-plan", WorkingDir: t.TempDir(), Prompt: []byte("plan"), Schema: []byte(`{"type":"object"}`), Permission: domain.PermissionReadOnly,
			Budget: domain.Budget{WallTimeSeconds: 600, MaxOutputBytes: 1 << 20},
		}, func(event domain.RunEvent) error {
			if event.Summary == "thinking" {
				thinking <- struct{}{}
			}
			return nil
		})
		ended <- err
	}()
	select {
	case <-thinking:
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not start")
	}
	if _, err := service.SaveRuntime("slow", string(declaration)); err != nil {
		t.Fatal(err)
	}

	Shutdown(service)
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("a call ended by quitting does not succeed")
		}
	case <-time.After(time.Second):
		t.Fatal("the call outlived quitting")
	}
}

// Quitting waits for each A2A turn to end, the update that records how it
// ended included, before it closes the store: a turn still writing would
// lose that write, and on Windows keep the database open past the quit.
func TestQuittingWaitsForTheBusTurnsToEnd(t *testing.T) {
	t.Parallel()
	service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
	// The lifetime New gives a service, which quitting ends.
	service.processes = proc.NewOwner("")
	service.lifetime, service.endLifetime = context.WithCancel(proc.WithOwner(context.Background(), service.processes))
	if err := service.bus.RegisterAgent(a2a.AgentCard{Name: "slow", Description: "ends a while after it is told to", Version: "1"},
		func(ctx context.Context, _ *a2a.Bus, _ a2a.Task, _ a2a.Message) error {
			<-ctx.Done()
			// Long enough that a quit that did not wait would close the
			// store first.
			time.Sleep(50 * time.Millisecond)
			return ctx.Err()
		}); err != nil {
		t.Fatal(err)
	}
	task, err := service.bus.SendMessage(service.context(), "slow", a2a.MessageSendParams{Message: a2a.Message{Parts: []a2a.Part{a2a.TextPart("wait")}}})
	if err != nil {
		t.Fatal(err)
	}
	Shutdown(service)
	ended, err := service.bus.GetTask(task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !ended.Status.State.Terminal() {
		t.Fatalf("Shutdown returned with the turn still %s", ended.Status.State)
	}
}
