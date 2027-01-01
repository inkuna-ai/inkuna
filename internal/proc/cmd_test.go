package proc

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// environment is this test's environment without a mark it may have
// inherited, as when an Inkuna runs these tests as a check, playing role.
func environment(role string, extra ...string) []string {
	kept := make([]string, 0, 64)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, InstanceVariable+"=") && !strings.HasPrefix(entry, "PROC_TEST_") {
			kept = append(kept, entry)
		}
	}
	return append(append(kept, "PROC_TEST_ROLE="+role), extra...)
}

func TestCommandCarriesItsOwnersMark(t *testing.T) {
	t.Parallel()
	ctx := WithOwner(context.Background(), NewOwner("inkuna-test"))
	command := Command(ctx, os.Args[0])
	// The owner's mark wins over one the environment already has.
	command.Env = environment("mark", Mark("stale"))
	output, err := command.Output()
	if err != nil || string(output) != "inkuna-test" {
		t.Fatalf("Output = %q, %v; want the owner's mark", output, err)
	}

	unowned := Command(context.Background(), os.Args[0])
	unowned.Env = environment("mark")
	if output, err := unowned.Output(); err != nil || string(output) != "unmarked" {
		t.Fatalf("without an owner Output = %q, %v; want no mark", output, err)
	}

	unnamed := Command(WithOwner(context.Background(), NewOwner("")), os.Args[0])
	unnamed.Env = environment("mark")
	if output, err := unnamed.Output(); err != nil || string(output) != "unmarked" {
		t.Fatalf("with an owner without an ID Output = %q, %v; want no mark", output, err)
	}
}

func TestInteractiveCarriesNoMark(t *testing.T) {
	t.Parallel()
	ctx := WithOwner(context.Background(), NewOwner("inkuna-test"))
	command := Interactive(ctx, os.Args[0])
	// Inherited, as by an Inkuna that an Inkuna started.
	command.Env = environment("mark", Mark("inherited"))
	output, err := command.CombinedOutput()
	if err != nil || string(output) != "unmarked" {
		t.Fatalf("CombinedOutput = %q, %v; a sign-in must carry no mark", output, err)
	}
}

func TestOutputKeepsStandardErrorForTheExitError(t *testing.T) {
	t.Parallel()
	command := Command(context.Background(), os.Args[0])
	command.Env = environment("fail")
	output, err := command.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("Output error = %v, want exit status 3", err)
	}
	if string(output) != "partial" || string(exit.Stderr) != "it broke" {
		t.Fatalf("Output = %q with stderr %q", output, exit.Stderr)
	}

	combined := Command(context.Background(), os.Args[0])
	combined.Env = environment("fail")
	if output, err := combined.CombinedOutput(); err == nil || string(output) != "partialit broke" {
		t.Fatalf("CombinedOutput = %q, %v", output, err)
	}

	set := Command(context.Background(), os.Args[0])
	set.Stdout = os.Stdout
	if _, err := set.Output(); err == nil {
		t.Fatal("Output with Stdout set must refuse, as exec's does")
	}
}

func TestOutputKeepsOnlyTheStartOfStandardError(t *testing.T) {
	t.Parallel()
	command := Command(context.Background(), os.Args[0])
	command.Env = environment("noisy")
	_, err := command.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("Output error = %v, want an exit error", err)
	}
	if len(exit.Stderr) != stderrCap {
		t.Fatalf("kept %d bytes of standard error, want the first %d", len(exit.Stderr), stderrCap)
	}
}

// TestCleanupStartsAfterItsOwnerClosed puts back what a command shutdown
// interrupted, as a rollback does: its context has ended and its owner has
// closed, and it still runs, marked.
func TestCleanupStartsAfterItsOwnerClosed(t *testing.T) {
	t.Parallel()
	owner := NewOwner("inkuna-test")
	ctx, cancel := context.WithCancel(WithOwner(context.Background(), owner))
	cancel()
	owner.Close(time.Second)

	refused := Command(ctx, os.Args[0])
	refused.Env = environment("mark")
	if err := refused.Start(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start after Close = %v, want ErrClosed", err)
	}
	rollback := Command(Cleanup(ctx), os.Args[0])
	rollback.Env = environment("mark")
	if output, err := rollback.Output(); err != nil || string(output) != "inkuna-test" {
		t.Fatalf("cleanup Output = %q, %v; want it to run with the owner's mark", output, err)
	}
	if running := owner.Close(time.Second); running != 0 {
		t.Fatalf("the cleanup is still counted: %d running", running)
	}
}

func TestOwnerCloseWaitsForWhatIsRunningAndRefusesNewStarts(t *testing.T) {
	t.Parallel()
	owner := NewOwner("inkuna-test")
	ctx, cancel := context.WithCancel(WithOwner(context.Background(), owner))
	defer cancel()
	command := Command(ctx, os.Args[0])
	command.Env = environment("child", "PROC_TEST_FILE="+filepath.Join(t.TempDir(), "ticks"))
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(waited)
	}()

	// Close ends nothing itself: its caller cancels first.
	if running := owner.Close(100 * time.Millisecond); running != 1 {
		t.Fatalf("Close with a process still running = %d, want 1", running)
	}
	late := Command(ctx, os.Args[0])
	late.Env = environment("mark")
	if err := late.Start(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Start after Close = %v, want ErrClosed", err)
	}

	cancel()
	if running := owner.Close(WaitDelay + 10*time.Second); running != 0 {
		t.Fatalf("Close after the cancel = %d, want 0", running)
	}
	select {
	case <-waited:
	default:
		t.Fatal("Close returned before the process was waited on")
	}
}

func TestInteractiveEndsTheSignInButNotWhatItOpened(t *testing.T) {
	t.Parallel()
	ticks := filepath.Join(t.TempDir(), "ticks")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := Interactive(ctx, os.Args[0])
	command.Env = environment("signin", "PROC_TEST_FILE="+ticks)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("the sign-in did not open its browser: %q, %v", line, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	browser, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = browser.Kill() })
	deadline := time.Now().Add(10 * time.Second)
	for size(ticks) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if size(ticks) == 0 {
		t.Fatal("the browser never ran")
	}

	cancel()
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("the cancelled sign-in exited as though it finished")
		}
	case <-time.After(WaitDelay + 10*time.Second):
		t.Fatal("the cancelled sign-in did not end")
	}
	before := size(ticks)
	deadline = time.Now().Add(10 * time.Second)
	for size(ticks) == before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if size(ticks) == before {
		t.Fatal("ending the sign-in ended the browser it opened")
	}
}

// Kill ends what is running, and what starts after it, but not a cleanup,
// which puts back what the others left half done.
func TestOwnerKillEndsAllButCleanups(t *testing.T) {
	t.Parallel()
	owner := NewOwner("inkuna-test")
	ctx := WithOwner(context.Background(), owner)
	start := func(ctx context.Context) <-chan struct{} {
		t.Helper()
		command := Command(ctx, os.Args[0])
		command.Env = environment("child", "PROC_TEST_FILE="+filepath.Join(t.TempDir(), "ticks"))
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() {
			_ = command.Wait()
			close(ended)
		}()
		t.Cleanup(func() {
			_ = Kill(command.Cmd)
			<-ended
		})
		return ended
	}
	running, cleanup := start(ctx), start(Cleanup(ctx))
	owner.Kill()
	for what, ended := range map[string]<-chan struct{}{"running": running, "started after Kill": start(ctx)} {
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("the process %s was not ended", what)
		}
	}
	select {
	case <-cleanup:
		t.Fatal("Kill ended a cleanup")
	case <-time.After(100 * time.Millisecond):
	}
}
