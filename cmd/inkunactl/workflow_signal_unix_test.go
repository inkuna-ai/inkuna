//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

// TestMain lets the test binary be inkunactl itself, and the CLI a worker
// runs, so a test can send inkunactl a real signal and see what becomes of
// its workers.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--test-as-inkunactl":
			os.Args = append(os.Args[:1], os.Args[2:]...)
			main()
			os.Exit(0)
		case "--test-as-worker":
			workForever(os.Args[2], slices.Contains(os.Args[3:], "stubborn"))
		}
	}
	os.Exit(m.Run())
}

// workForever is a worker that never finishes: it says it has started by
// writing its process ID to ready. A stubborn one also ignores being asked
// to stop.
func workForever(ready string, stubborn bool) {
	if stubborn {
		signal.Ignore(syscall.SIGTERM)
	}
	_, _ = io.ReadAll(os.Stdin)
	if err := os.WriteFile(ready+".new", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(2)
	}
	if err := os.Rename(ready+".new", ready); err != nil {
		os.Exit(2)
	}
	for {
		time.Sleep(time.Hour)
	}
}

// realInkuna is a data directory and a repository for inkunactl to run on
// as its own process, whose one runtime is a worker that never finishes.
type realInkuna struct {
	dataDir, repository, home, ready string
}

func newRealInkuna(t *testing.T, stubborn, orchestrated bool) realInkuna {
	t.Helper()
	real := realInkuna{dataDir: t.TempDir(), repository: t.TempDir(), home: t.TempDir(), ready: filepath.Join(t.TempDir(), "worker.pid")}
	rules := `version: 1
rules:
  - name: default
    when:
      kind: [research]
    then:
      stages:
        - id: investigate
          kind: agent
          agent: researcher
          permission: read-only
        - id: review
          kind: approval
          dependsOn: [investigate]
`
	if err := os.MkdirAll(filepath.Join(real.repository, ".inkuna"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real.repository, ".inkuna", "rules.yaml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "initial"}} {
		command := exec.Command("git", args...)
		command.Dir = real.repository
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	const name = domain.Runtime("test-cli")
	worker := []string{"--test-as-worker", real.ready}
	if stubborn {
		worker = append(worker, "stubborn")
	}
	file := config.DefaultFile()
	file.Orchestrator.Disabled, file.Orchestrator.Runtime = !orchestrated, name
	file.Orchestrator.Jev.Disabled = true
	file.Notifications.Desktop = false
	file.Repositories = []config.RepositoryConfig{{Name: "demo", Path: real.repository, DefaultRuntime: name}}
	file.Runtimes = config.RuntimesConfig{name: {Label: "Test CLI", Binary: os.Args[0], Args: worker, ReadOnlyArgs: []string{"--ro"}, Stdin: "prompt", Output: "text"}}
	if err := config.WriteFile(filepath.Join(real.dataDir, "inkuna.yaml"), file); err != nil {
		t.Fatal(err)
	}
	return real
}

// command is inkunactl as its own process. Its home is the test's, so it
// reads no keychain or settings of the person running the tests.
func (real realInkuna) command(args ...string) *exec.Cmd {
	command := exec.Command(os.Args[0], append([]string{"--test-as-inkunactl", "workflow"}, args...)...)
	command.Dir = real.repository
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "INKUNA_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "LINEAR_API_KEY=") && !strings.HasPrefix(entry, "TYPESAFE_API_KEY=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "HOME="+real.home, config.EnvDataDir+"="+real.dataDir)
	return command
}

// signalled runs inkunactl until its worker has started, sends it signals,
// each once it has said what it did about the one before, and returns how
// it exited and the worker's process ID.
func (real realInkuna) signalled(t *testing.T, signals map[string]os.Signal, says []string, args ...string) (workflowOutcome, int) {
	t.Helper()
	command := real.command(args...)
	var stdout bytes.Buffer
	stderr := &watchedText{}
	command.Stdout, command.Stderr = &stdout, stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	// How it exited is read from its ProcessState once it has.
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = command.Wait()
	}()
	worker := 0
	t.Cleanup(func() {
		_ = command.Process.Kill()
		if worker != 0 {
			_ = syscall.Kill(worker, syscall.SIGKILL)
		}
	})
	deadline := time.Now().Add(fixture.Wait)
	for worker == 0 {
		if data, err := os.ReadFile(real.ready); err == nil {
			if worker, err = strconv.Atoi(string(data)); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-exited:
			t.Fatalf("inkunactl exited before its worker started: %v\n%s%s", command.ProcessState, stdout.String(), stderr.written())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the worker never started: %s", stderr.written())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, said := range says {
		if err := command.Process.Signal(signals[said]); err != nil {
			t.Fatal(err)
		}
		stderr.waitFor(t, said)
	}
	select {
	case <-exited:
	case <-time.After(fixture.Wait):
		t.Fatalf("inkunactl did not exit: %s", stderr.written())
	}
	return workflowOutcome{code: command.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.written()}, worker
}

// plan plans a task with inkunactl, for run to start.
func (real realInkuna) plan(t *testing.T) pkgengine.Plan {
	t.Helper()
	output, err := real.command("plan", "--json", "--kind", "research", "Look into it").Output()
	if err != nil {
		t.Fatalf("plan: %v\n%s", err, output)
	}
	var envelope struct{ Result pkgengine.Plan }
	if err := json.Unmarshal(output, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Result
}

func ended(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("worker %d outlived inkunactl", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A real signal to a real inkunactl cancels its run, which is stored
// cancelled with its worker gone, exits 3, and says how to resume it.
func TestARealSignalCancelsTheRunAndItsWorker(t *testing.T) {
	t.Parallel()
	const stopping, forcing = "press Ctrl-C again", "ending the workers now"
	for _, test := range []struct {
		name    string
		signals map[string]os.Signal
		says    []string
	}{
		{"SIGINT", map[string]os.Signal{stopping: os.Interrupt}, []string{stopping}},
		{"SIGTERM", map[string]os.Signal{stopping: syscall.SIGTERM}, []string{stopping}},
		{"SIGHUP", map[string]os.Signal{stopping: syscall.SIGHUP}, []string{stopping}},
		{"SIGINT twice at a stubborn worker", map[string]os.Signal{stopping: os.Interrupt, forcing: os.Interrupt}, []string{stopping, forcing}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			real := newRealInkuna(t, len(test.says) > 1, false)
			plan := real.plan(t)
			outcome, worker := real.signalled(t, test.signals, test.says, "run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
			var run pkgengine.Run
			outcome.envelope(t).result(t, &run)
			if outcome.code != exitCancelled || run.State != pkgengine.RunCancelled {
				t.Fatalf("run = %d %q: %+v", outcome.code, outcome.stderr, run)
			}
			if !strings.Contains(outcome.stderr, fmt.Sprintf("inkunactl workflow resume --round 1 %s", run.ID)) {
				t.Fatalf("stderr does not say how to resume: %q", outcome.stderr)
			}
			ended(t, worker)
		})
	}
}

// A signal while planning ends the planning call too, rather than leaving
// it running with nobody to read its answer.
func TestARealSignalEndsPlanningAndItsCall(t *testing.T) {
	t.Parallel()
	real := newRealInkuna(t, false, true)
	outcome, worker := real.signalled(t, map[string]os.Signal{"press Ctrl-C again": os.Interrupt}, []string{"press Ctrl-C again"}, "plan", "--json", "--kind", "research", "Look into it")
	if envelope := outcome.envelope(t); outcome.code != exitCancelled || len(envelope.Result) != 0 {
		t.Fatalf("plan = %d %q: %+v", outcome.code, outcome.stderr, envelope)
	}
	ended(t, worker)
}
