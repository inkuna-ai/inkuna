package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// TestMain lets the test binary play three standalone roles for real-process
// lifecycle tests without relying on a shell:
//   - --engine-test-owner: holds engine.Open on a data directory until stdin closes.
//   - --engine-test-worker: acts as a declared template runtime that records
//     its argv and WORKER_SECRET, optionally spawns a grandchild in its process
//     group/job, and either blocks until killed or waits for a release file.
//   - --engine-test-grandchild: writes its PID and sleeps until killed.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--engine-test-owner":
			runOwnerHelper(os.Args[2:])
		case "--engine-test-worker":
			runWorkerHelper(os.Args[2:])
		case "--engine-test-grandchild":
			runGrandchildHelper(os.Args[2:])
		}
	}
	os.Exit(m.Run())
}

func runOwnerHelper(args []string) {
	flags := flag.NewFlagSet("owner", flag.ExitOnError)
	dataDir := flags.String("data-dir", "", "")
	readyFile := flags.String("ready", "", "")
	_ = flags.Parse(args)

	ctx := context.Background()
	local, err := Open(ctx, Options{
		DataDir:    *dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	writeFileAtomic(*readyFile, fmt.Sprintf("%d\n", os.Getpid()))
	// Block until the parent closes stdin, then close cleanly.
	_, _ = io.ReadAll(os.Stdin)
	if err := local.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	os.Exit(0)
}

func runWorkerHelper(args []string) {
	flags := flag.NewFlagSet("worker", flag.ExitOnError)
	workerReady := flags.String("worker-ready", "", "")
	grandchildReady := flags.String("grandchild-ready", "", "")
	releaseFile := flags.String("release", "", "")
	argvFile := flags.String("argv-file", "", "")
	secretFile := flags.String("secret-file", "", "")
	hold := flags.Bool("hold", false, "")
	_ = flags.Bool("ro", false, "")
	_ = flags.Bool("rw", false, "")
	_ = flags.Parse(args)

	_, _ = io.ReadAll(os.Stdin)

	if *argvFile != "" {
		writeFileAtomic(*argvFile, strings.Join(os.Args, "\n"))
	}
	if *secretFile != "" {
		writeFileAtomic(*secretFile, os.Getenv("WORKER_SECRET"))
	}

	var grandchild *exec.Cmd
	if *grandchildReady != "" {
		grandchild = exec.Command(os.Args[0], "--engine-test-grandchild", "--ready", *grandchildReady)
		if err := grandchild.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		for !fileExists(*grandchildReady) {
			time.Sleep(15 * time.Millisecond)
		}
	}
	if *workerReady != "" {
		writeFileAtomic(*workerReady, fmt.Sprintf("%d\n", os.Getpid()))
	}
	if *releaseFile != "" {
		for !fileExists(*releaseFile) {
			time.Sleep(15 * time.Millisecond)
		}
		if grandchild != nil && grandchild.Process != nil {
			_ = grandchild.Process.Kill()
			_ = grandchild.Wait()
		}
	} else if *hold {
		for {
			time.Sleep(time.Hour)
		}
	}
	fmt.Println(`{"version":1,"status":"completed","summary":"worker done"}`)
	os.Exit(0)
}

func runGrandchildHelper(args []string) {
	flags := flag.NewFlagSet("grandchild", flag.ExitOnError)
	readyFile := flags.String("ready", "", "")
	_ = flags.Parse(args)
	if *readyFile != "" {
		writeFileAtomic(*readyFile, fmt.Sprintf("%d\n", os.Getpid()))
	}
	for {
		time.Sleep(time.Hour)
	}
}

func writeFileAtomic(path, content string) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		os.Exit(2)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Exit(2)
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Size() > 0
}

// memorySecrets is a noninteractive extension.SecretStore backed by a map.
type memorySecrets struct {
	mu     sync.RWMutex
	values map[string]string
}

func (store *memorySecrets) Get(_ context.Context, name string) (string, error) {
	store.mu.RLock()
	defer store.mu.RUnlock()
	value, ok := store.values[name]
	if !ok {
		return "", extension.ErrSecretNotFound
	}
	return value, nil
}

func (store *memorySecrets) Set(_ context.Context, name, value string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.values == nil {
		store.values = map[string]string{}
	}
	store.values[name] = value
	return nil
}

func (store *memorySecrets) Delete(_ context.Context, name string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	delete(store.values, name)
	return nil
}

type secretExt struct {
	name  string
	store extension.SecretStore
}

func (ext secretExt) Name() string { return ext.name }
func (ext secretExt) Register(registrar extension.Registrar) error {
	registrar.SecretStore(ext.store)
	return nil
}

func memorySecretExtension(initial map[string]string) extension.Extension {
	copied := make(map[string]string, len(initial))
	for k, v := range initial {
		copied[k] = v
	}
	return secretExt{name: "headless-secrets", store: &memorySecrets{values: copied}}
}

// realSubprocessEnv builds a temporary git repository and data directory whose
// inkuna.yaml declares our test binary as a template runtime ("test-cli").
type realSubprocessEnv struct {
	dataDir string
	repoDir string
	runtime domain.Runtime
}

func newRealSubprocessEnv(t *testing.T, workerArgs []string, declaredSecrets []string) realSubprocessEnv {
	t.Helper()
	dataDir := t.TempDir()
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)

	// One read-only agent stage followed by approval so the worker runs in
	// repoDir without needing a worktree or git push.
	rulesYAML := `version: 1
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
	rulesPath := filepath.Join(repoDir, ".inkuna", "rules.yaml")
	if err := os.MkdirAll(filepath.Dir(rulesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulesPath, []byte(rulesYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	const rtName = domain.Runtime("test-cli")
	file := config.DefaultFile()
	file.DataDir = dataDir
	file.Orchestrator.Disabled = true
	file.Notifications.Desktop = false
	file.Repositories = []config.RepositoryConfig{{
		Name:           "demo",
		Path:           repoDir,
		DefaultRuntime: rtName,
	}}
	for _, name := range declaredSecrets {
		file.Secrets = append(file.Secrets, config.SecretRef{Name: name})
	}
	file.Runtimes = config.RuntimesConfig{
		rtName: {
			Label:        "Test CLI",
			Binary:       os.Args[0],
			Args:         append([]string{"--engine-test-worker"}, workerArgs...),
			ReadOnlyArgs: []string{"--ro"},
			WriteArgs:    []string{"--rw"},
			Stdin:        "prompt",
			Output:       "text",
			Secrets:      declaredSecrets,
		},
	}
	if err := config.WriteFile(filepath.Join(dataDir, "inkuna.yaml"), file); err != nil {
		t.Fatal(err)
	}
	return realSubprocessEnv{dataDir: dataDir, repoDir: repoDir, runtime: rtName}
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
}

func adoptedProjectID(t *testing.T, local *Local) ProjectID {
	t.Helper()
	store, err := local.store()
	if err != nil {
		t.Fatal(err)
	}
	projects, err := store.AllProjects(context.Background())
	if err != nil || len(projects) == 0 {
		t.Fatalf("projects = %v, %v", projects, err)
	}
	return ProjectID(projects[0].ID)
}

func planApproveStart(t *testing.T, local *Local, project ProjectID, prefix string) Run {
	t.Helper()
	ctx := context.Background()
	plan, err := local.Plan(ctx, PlanRequest{
		OperationID: OperationID(prefix + ":plan"),
		Project:     project,
		Task:        &TaskRequest{Title: "Inspect", Objective: "Inspect repository", Kind: "research"},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	approval, err := local.Approve(ctx, ApproveRequest{
		OperationID: OperationID(prefix + ":approve"),
		Plan:        plan.ID,
		Digest:      plan.Digest,
	})
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	run, err := local.Start(ctx, StartRequest{
		OperationID: OperationID(prefix + ":start"),
		Approval:    approval.ID,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return run
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for PID file %s", path)
	return 0
}

func waitForProcessGone(t *testing.T, what string, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s (pid %d) is still running (orphaned)", what, pid)
}

func waitForRunState(t *testing.T, local *Local, id RunID, want RunState) Run {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		run, err := local.Run(context.Background(), id)
		if err == nil && run.State == want {
			return run
		}
		time.Sleep(25 * time.Millisecond)
	}
	run, err := local.Run(context.Background(), id)
	t.Fatalf("run %s did not reach %s (got %+v, err %v)", id, want, run, err)
	return Run{}
}

func TestOpenRejectsUnknownShutdownPolicy(t *testing.T) {
	t.Parallel()
	local, err := Open(context.Background(), Options{
		DataDir:        t.TempDir(),
		ShutdownPolicy: ShutdownPolicy("later"),
	})
	if err == nil || local != nil {
		t.Fatalf("Open with unknown policy = %v, %v; want error and nil engine", local, err)
	}
}

// Two OS processes cannot own the same data directory at once. The second
// gets ErrDataDirInUse until the first closes and releases the lock.
func TestOpenRefusesASecondProcessOwningTheDataDirectory(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	readyFile := filepath.Join(t.TempDir(), "owner.ready")

	cmd := exec.Command(os.Args[0], "--engine-test-owner", "--data-dir", dataDir, "--ready", readyFile)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	waitForPIDFile(t, readyFile)

	second, err := Open(context.Background(), Options{
		DataDir:    dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if !errors.Is(err, ErrDataDirInUse) || second != nil {
		t.Fatalf("second process Open = %v, %v; want ErrDataDirInUse", second, err)
	}

	// Tell the owning process to close cleanly.
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("owner process exited with %v: %s", err, stderr.String())
	}

	reopened, err := Open(context.Background(), Options{
		DataDir:    dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatalf("Open after first process closed: %v", err)
	}
	if err := reopened.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCancelEndsWorkerAndGrandchildProcesses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workerReady := filepath.Join(dir, "worker.pid")
	grandchildReady := filepath.Join(dir, "grandchild.pid")
	env := newRealSubprocessEnv(t, []string{
		"--hold",
		"--worker-ready", workerReady,
		"--grandchild-ready", grandchildReady,
	}, nil)

	ctx := context.Background()
	local, err := Open(ctx, Options{
		DataDir:    env.dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close(ctx) }()

	run := planApproveStart(t, local, adoptedProjectID(t, local), "cancel")
	workerPID := waitForPIDFile(t, workerReady)
	grandchildPID := waitForPIDFile(t, grandchildReady)

	if _, err := local.Cancel(ctx, CancelRequest{OperationID: "cancel:stop", Run: run.ID}); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	waitForRunState(t, local, run.ID, RunCancelled)
	waitForProcessGone(t, "worker", workerPID)
	waitForProcessGone(t, "grandchild", grandchildPID)
}

func TestCloseCancelPolicyStopsWorkEndsChildrenFlushesStateAndReleasesLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workerReady := filepath.Join(dir, "worker.pid")
	grandchildReady := filepath.Join(dir, "grandchild.pid")
	env := newRealSubprocessEnv(t, []string{
		"--hold",
		"--worker-ready", workerReady,
		"--grandchild-ready", grandchildReady,
	}, nil)

	ctx := context.Background()
	local, err := Open(ctx, Options{
		DataDir:        env.dataDir,
		ShutdownPolicy: ShutdownCancel,
		Extensions:     []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatal(err)
	}
	local.eventPoll = time.Hour // prove Close wakes the stream without waiting for poll

	changes, err := local.Changes(ctx, ChangeQuery{}, "")
	if err != nil {
		t.Fatal(err)
	}
	streamErr := make(chan error, 1)
	go func() {
		for {
			_, err := changes.Next(ctx)
			if err != nil {
				streamErr <- err
				return
			}
		}
	}()

	project := adoptedProjectID(t, local)
	run := planApproveStart(t, local, project, "close-cancel")
	workerPID := waitForPIDFile(t, workerReady)
	grandchildPID := waitForPIDFile(t, grandchildReady)

	if err := local.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-streamErr:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("open Changes stream after Close = %v, want ErrClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("open Changes stream did not wake up on Close")
	}

	// Post-close operations are immediately refused with ErrClosed.
	if _, err := local.Run(ctx, run.ID); !errors.Is(err, ErrClosed) {
		t.Fatalf("Run after Close = %v, want ErrClosed", err)
	}
	if _, err := local.Plan(ctx, PlanRequest{OperationID: "after:close", Project: project, Task: &TaskRequest{Objective: "x", Kind: "research"}}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Plan after Close = %v, want ErrClosed", err)
	}
	if _, err := local.Changes(ctx, ChangeQuery{}, ""); !errors.Is(err, ErrClosed) {
		t.Fatalf("Changes after Close = %v, want ErrClosed", err)
	}
	if err := local.Close(ctx); err != nil {
		t.Fatalf("second Close = %v", err)
	}

	waitForProcessGone(t, "worker", workerPID)
	waitForProcessGone(t, "grandchild", grandchildPID)

	// Reopening confirms the lock was released and the run's cancelled state was flushed.
	reopened, err := Open(ctx, Options{
		DataDir:    env.dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	defer func() { _ = reopened.Close(ctx) }()
	stored, err := reopened.Run(ctx, run.ID)
	if err != nil {
		t.Fatalf("Run after reopen: %v", err)
	}
	if stored.State != RunCancelled {
		t.Fatalf("flushed run state = %s, want %s", stored.State, RunCancelled)
	}
}

func TestCloseDrainPolicyWaitsForActiveRunThenFlushesAndUnlocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workerReady := filepath.Join(dir, "worker.pid")
	grandchildReady := filepath.Join(dir, "grandchild.pid")
	releaseFile := filepath.Join(dir, "release")
	env := newRealSubprocessEnv(t, []string{
		"--worker-ready", workerReady,
		"--grandchild-ready", grandchildReady,
		"--release", releaseFile,
	}, nil)

	ctx := context.Background()
	local, err := Open(ctx, Options{
		DataDir:        env.dataDir,
		ShutdownPolicy: ShutdownDrain,
		Extensions:     []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatal(err)
	}

	project := adoptedProjectID(t, local)
	run := planApproveStart(t, local, project, "drain-ok")
	workerPID := waitForPIDFile(t, workerReady)
	grandchildPID := waitForPIDFile(t, grandchildReady)

	drainCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	closeDone := make(chan error, 1)
	go func() { closeDone <- local.Close(drainCtx) }()

	// Wait until Close has stopped accepting new work.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := local.Run(ctx, run.ID); errors.Is(err, ErrClosed) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := local.Plan(ctx, PlanRequest{OperationID: "during:drain", Project: project, Task: &TaskRequest{Objective: "x", Kind: "research"}}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Plan while draining = %v, want ErrClosed", err)
	}
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned before the active run drained: %v", err)
	default:
	}

	// Release the worker so the active stage finishes cleanly.
	writeFileAtomic(releaseFile, "go\n")
	if err := <-closeDone; err != nil {
		t.Fatalf("Close(drain) = %v, want nil", err)
	}
	waitForProcessGone(t, "worker", workerPID)
	waitForProcessGone(t, "grandchild", grandchildPID)

	reopened, err := Open(ctx, Options{
		DataDir:    env.dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatalf("Open after drained Close: %v", err)
	}
	defer func() { _ = reopened.Close(ctx) }()
	stored, err := reopened.Run(ctx, run.ID)
	if err != nil {
		t.Fatalf("Run after reopen: %v", err)
	}
	if stored.State != RunCompleted {
		t.Fatalf("drained run state = %s, want %s", stored.State, RunCompleted)
	}
	// The run worked while its worker was held, and its time is kept across
	// the reopen.
	if stored.ActiveMs <= 0 || stored.ActiveMs > stored.ElapsedMs || stored.ElapsedMs != stored.FinishedAt.Sub(stored.StartedAt).Milliseconds() {
		t.Fatalf("drained run took %dms active of %dms elapsed, from %v to %v", stored.ActiveMs, stored.ElapsedMs, stored.StartedAt, stored.FinishedAt)
	}
}

func TestCloseDrainPolicyCancelsOnDeadlineAndReleasesLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	workerReady := filepath.Join(dir, "worker.pid")
	grandchildReady := filepath.Join(dir, "grandchild.pid")
	env := newRealSubprocessEnv(t, []string{
		"--hold",
		"--worker-ready", workerReady,
		"--grandchild-ready", grandchildReady,
	}, nil)

	ctx := context.Background()
	local, err := Open(ctx, Options{
		DataDir:        env.dataDir,
		ShutdownPolicy: ShutdownDrain,
		Extensions:     []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatal(err)
	}

	run := planApproveStart(t, local, adoptedProjectID(t, local), "drain-timeout")
	workerPID := waitForPIDFile(t, workerReady)
	grandchildPID := waitForPIDFile(t, grandchildReady)

	shortCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	if err := local.Close(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close with expired drain deadline = %v, want context.DeadlineExceeded", err)
	}

	waitForProcessGone(t, "worker", workerPID)
	waitForProcessGone(t, "grandchild", grandchildPID)

	reopened, err := Open(ctx, Options{
		DataDir:    env.dataDir,
		Extensions: []extension.Extension{memorySecretExtension(nil)},
	})
	if err != nil {
		t.Fatalf("Open after timed-out drain Close: %v", err)
	}
	defer func() { _ = reopened.Close(ctx) }()
	stored, err := reopened.Run(ctx, run.ID)
	if err != nil {
		t.Fatalf("Run after reopen: %v", err)
	}
	if stored.State != RunCancelled {
		t.Fatalf("cancelled run state after drain timeout = %s, want %s", stored.State, RunCancelled)
	}
}

// A noninteractive SecretStore supplies declared secrets to workers through
// the process environment without touching the OS keychain and without putting
// secret values in CLI arguments or stored run events. An environment variable
// overrides the store the same way.
func TestNonInteractiveSecretProviderSuppliesWorkerWithoutCLIArgs(t *testing.T) {
	// Serial because the second case uses t.Setenv for the environment override.
	const storeSecret = "inkuna-store-secret-987654"
	const envSecret = "inkuna-env-secret-123456"

	runCase := func(t *testing.T, name, wantSecret string) {
		dir := t.TempDir()
		argvFile := filepath.Join(dir, "argv.txt")
		secretFile := filepath.Join(dir, "secret.txt")
		env := newRealSubprocessEnv(t, []string{
			"--argv-file", argvFile,
			"--secret-file", secretFile,
		}, []string{"WORKER_SECRET"})

		ctx := context.Background()
		local, err := Open(ctx, Options{
			DataDir: env.dataDir,
			Extensions: []extension.Extension{
				memorySecretExtension(map[string]string{"WORKER_SECRET": storeSecret}),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = local.Close(ctx) }()

		run := planApproveStart(t, local, adoptedProjectID(t, local), name)
		waitForRunState(t, local, run.ID, RunCompleted)

		gotSecret, err := os.ReadFile(secretFile)
		if err != nil {
			t.Fatalf("read worker secret file: %v", err)
		}
		if string(gotSecret) != wantSecret {
			t.Fatalf("worker saw WORKER_SECRET=%q, want %q", string(gotSecret), wantSecret)
		}

		gotArgv, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatalf("read worker argv file: %v", err)
		}
		if strings.Contains(string(gotArgv), wantSecret) || strings.Contains(string(gotArgv), storeSecret) {
			t.Fatalf("secret leaked into worker CLI arguments:\n%s", string(gotArgv))
		}

		// No run event carries the secret value either.
		stream, err := local.RunEvents(ctx, run.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stream.Close() }()
		for {
			readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			ev, err := stream.Next(readCtx)
			cancel()
			if errors.Is(err, io.EOF) || errors.Is(err, context.DeadlineExceeded) {
				break
			}
			if err != nil {
				t.Fatalf("RunEvents: %v", err)
			}
			raw, _ := json.Marshal(ev)
			if strings.Contains(string(raw), wantSecret) || strings.Contains(string(raw), storeSecret) {
				t.Fatalf("secret leaked into run event: %s", string(raw))
			}
		}
	}

	t.Setenv("WORKER_SECRET", "")
	t.Run("extension SecretStore", func(t *testing.T) {
		runCase(t, "store", storeSecret)
	})

	t.Setenv("WORKER_SECRET", envSecret)
	t.Run("environment override", func(t *testing.T) {
		runCase(t, "env", envSecret)
	})
}
