package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/proc"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// processTestService is a service built by New, which gives it the
// lifetime its processes run under, on a data directory of its own.
func processTestService(t *testing.T, configuration config.Config) *Service {
	t.Helper()
	service, err := New(t.TempDir(), extension.Product{}, nil, WithConfiguration(configuration))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Shutdown(context.Background()) })
	return service
}

// TestQuittingEndsASignInWaitingForThePerson starts Claude Code's sign-in,
// which waits for the person in the browser, and quits. Shutdown ends the
// sign-in and returns only once it has ended. The sign-in carries no mark,
// so a browser it opened is not taken for a worker after a crash.
func TestQuittingEndsASignInWaitingForThePerson(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	pidFile, markFile := filepath.Join(directory, "pid"), filepath.Join(directory, "mark")
	claude := fakecli.Write(t, filepath.Join(directory, "claude"), "#!/bin/sh\n"+
		"printf '%s' \"${"+proc.InstanceVariable+"-unmarked}\" > '"+markFile+"'\n"+
		"echo $$ > '"+pidFile+".tmp' && mv '"+pidFile+".tmp' '"+pidFile+"'\n"+
		"exec sleep 300\n")
	service := processTestService(t, config.Config{AuthTimeout: 10 * time.Minute, Binaries: config.Binaries{Claude: claude}})
	if InstanceID(service) == "" {
		t.Fatal("the service has no instance ID to leave out")
	}

	ended := make(chan error, 1)
	go func() {
		_, err := service.AuthenticateClaude()
		ended <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	var pid int
	for pid == 0 && time.Now().Before(deadline) {
		if text, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(text)))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the sign-in did not start")
	}

	service.Shutdown(context.Background())
	// The shell's process ID is not Windows', which the shim hides.
	if runtime.GOOS != "windows" {
		process, err := os.FindProcess(pid)
		if err == nil {
			err = process.Signal(syscall.Signal(0))
		}
		if !errors.Is(err, os.ErrProcessDone) {
			t.Fatalf("the sign-in (process %d) outlived Shutdown: %v", pid, err)
		}
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("a sign-in ended by quitting does not succeed")
		}
	case <-time.After(time.Second):
		t.Fatal("the sign-in outlived quitting")
	}
	if mark, err := os.ReadFile(markFile); err != nil || string(mark) != "unmarked" {
		t.Fatalf("the sign-in saw %s=%q (%v), want no mark", proc.InstanceVariable, mark, err)
	}
	if _, err := service.AuthenticateClaude(); err == nil {
		t.Fatal("a sign-in started after quitting must not run")
	}
}

// TestAVersionProbeCarriesTheMark runs a runtime's version probe, which no
// run starts, and checks that it carries the instance's mark, so a probe a
// crash left running is ended at the next startup.
func TestAVersionProbeCarriesTheMark(t *testing.T) {
	t.Parallel()
	probe := fakecli.Write(t, filepath.Join(t.TempDir(), "probe"), "#!/bin/sh\nprintf '%s' \"${"+proc.InstanceVariable+"-unmarked}\"\n")
	spec := agentruntime.Spec{Name: "probe", Binary: probe, VersionArgs: []string{"--version"}}
	service := processTestService(t, config.Config{HealthTimeout: 10 * time.Second, Runtimes: []agentruntime.Spec{spec}})
	check := service.runtimeHealth(spec)
	if want := InstanceID(service); check.Status != "ready" || check.Detail != want {
		t.Fatalf("runtimeHealth = %+v, want the probe to see %s=%s", check, proc.InstanceVariable, want)
	}
}
