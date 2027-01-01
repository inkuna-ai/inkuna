// Package proc starts subprocesses that end together with every process
// they start. exec.CommandContext kills only the process it started, so a
// git fetch's remote helper, a check's test runner, or a CLI's workers
// would keep running after a timeout or a cancel, holding the working
// directory and the output pipe open.
//
// Every process Inkuna starts goes through Command, or Interactive for a
// sign-in. boundary_test.go fails the build when other code calls
// exec.Command or exec.CommandContext.
package proc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// WaitDelay bounds how long Wait waits for the output after the process
// has ended, should a descendant that escaped Terminate still hold it open.
const WaitDelay = 5 * time.Second

// Cmd is an exec.Cmd whose every way of starting it (Start, Run, Output,
// and CombinedOutput) starts it as this package does: in Inkuna's job on
// Windows, carrying its owner's mark, and counted by that owner until Wait
// returns. Set its fields as an exec.Cmd's. Only Cmd's own Wait ends the
// count, so code that holds the embedded exec.Cmd still waits through Cmd.
type Cmd struct {
	*exec.Cmd
	owner       *Owner
	interactive bool
	cleanup     bool
	counted     bool
}

// Command is exec.CommandContext for a process that may start others: when
// ctx ends, Terminate ends the whole tree. It carries the mark of the Owner
// that ctx carries (WithOwner), and that Owner's Close waits for it.
func Command(ctx context.Context, name string, args ...string) *Cmd {
	command := exec.CommandContext(ctx, name, args...)
	Configure(command)
	command.Cancel = func() error { return Terminate(command) }
	command.WaitDelay = WaitDelay
	return &Cmd{Cmd: command, owner: ownerOf(ctx), cleanup: isCleanup(ctx)}
}

type cleanupKey struct{}

// Cleanup is ctx for a command that puts back what a failed or cancelled
// one left half done, such as restoring the index after a merge that
// shutdown interrupted. It is not cancelled with ctx, and it starts even
// once ctx's Owner has closed, so the rollback still runs. It still
// carries the owner's mark, and the owner still counts it.
func Cleanup(ctx context.Context) context.Context {
	return context.WithValue(context.WithoutCancel(ctx), cleanupKey{}, true)
}

func isCleanup(ctx context.Context) bool {
	cleanup, _ := ctx.Value(cleanupKey{}).(bool)
	return cleanup
}

// Interactive is Command for a sign-in, which opens the person's browser
// and waits for them. When ctx ends it ends the sign-in alone, never what
// the sign-in started: that may be the browser, when it was not already
// running. For the same reason it carries no mark and, on Windows, does not
// join Inkuna's job, so the browser stays open when Inkuna quits or
// crashes. A sign-in that a crash left running bills nothing, and waits
// out its own timeout. Its Owner's Close still waits for it.
func Interactive(ctx context.Context, name string, args ...string) *Cmd {
	command := exec.CommandContext(ctx, name, args...)
	command.Cancel = func() error { return terminateOne(command) }
	command.WaitDelay = WaitDelay
	return &Cmd{Cmd: command, owner: ownerOf(ctx), interactive: true}
}

// Start starts the command as exec.Cmd's Start does, but as Command
// describes. Once its Owner has closed, it refuses with ErrClosed, unless
// it was made under Cleanup.
func (command *Cmd) Start() error {
	if command.owner != nil {
		if !command.owner.add(command.cleanup) {
			return ErrClosed
		}
		command.counted = true
	}
	command.mark()
	if err := start(command.Cmd, !command.interactive); err != nil {
		command.done()
		return err
	}
	if command.counted && !command.interactive && !command.cleanup {
		command.owner.started(command)
	}
	return nil
}

// Wait waits for the command as exec.Cmd's Wait does, and then no longer
// counts it as running.
func (command *Cmd) Wait() error {
	defer command.done()
	return command.Cmd.Wait()
}

// Run starts the command and waits for it.
func (command *Cmd) Run() error {
	if err := command.Start(); err != nil {
		return err
	}
	return command.Wait()
}

// Output runs the command and returns its standard output. As with
// exec.Cmd's, an *exec.ExitError carries the start of standard error when
// Stderr was not set.
func (command *Cmd) Output() ([]byte, error) {
	if command.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var stdout bytes.Buffer
	command.Stdout = &stdout
	var stderr *cappedBuffer
	if command.Stderr == nil {
		stderr = &cappedBuffer{}
		command.Stderr = stderr
	}
	err := command.Run()
	var exit *exec.ExitError
	if stderr != nil && errors.As(err, &exit) {
		exit.Stderr = stderr.Bytes()
	}
	return stdout.Bytes(), err
}

// CombinedOutput runs the command and returns its standard output and
// standard error together.
func (command *Cmd) CombinedOutput() ([]byte, error) {
	if command.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	if command.Stderr != nil {
		return nil, errors.New("exec: Stderr already set")
	}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	return output.Bytes(), err
}

func (command *Cmd) done() {
	if command.counted {
		command.counted = false
		command.owner.remove(command)
	}
}

// mark puts the owner's mark last in the command's environment, so it wins
// over one inherited. An interactive command drops any mark it would
// inherit instead, since what it starts may be the person's browser.
func (command *Cmd) mark() {
	if command.interactive {
		if command.Env == nil {
			if _, inherited := os.LookupEnv(InstanceVariable); !inherited {
				return
			}
			command.Env = os.Environ()
		}
		kept := make([]string, 0, len(command.Env))
		for _, entry := range command.Env {
			name, _, _ := strings.Cut(entry, "=")
			// Windows ignores case in names; on Unix no one sets a mark that
			// differs only in case.
			if !strings.EqualFold(name, InstanceVariable) {
				kept = append(kept, entry)
			}
		}
		command.Env = kept
		return
	}
	if command.owner == nil || command.owner.instance == "" {
		return
	}
	environment := command.Env
	if environment == nil {
		environment = os.Environ()
	}
	command.Env = append(environment[:len(environment):len(environment)], Mark(command.owner.instance))
}

// ErrClosed is Start's error once the command's Owner has closed, because
// Inkuna is quitting.
var ErrClosed = errors.New("not started: Inkuna is quitting")

// Owner is one Inkuna as the processes it starts see it: the mark they
// carry, and how many are still running. A context carries it (WithOwner),
// so every process started under that context is marked and counted.
// Shutdown needs the count: a process started outside a run, such as a
// sign-in or a version probe, has no run to wait for it.
type Owner struct {
	instance string

	mu      sync.Mutex
	running int
	closed  bool
	idle    chan struct{}
	// live are the running commands Kill may end: not a sign-in, whose
	// process tree may hold the person's browser, nor a cleanup, which puts
	// back what the others left half done.
	live map[*Cmd]struct{}
	// killed is set by Kill, for a command that starts after it.
	killed bool
}

// NewOwner is the owner of the processes that the Inkuna with instance ID
// id starts. An empty id marks nothing, as for an Inkuna without a data
// directory, but the owner still counts.
func NewOwner(id string) *Owner {
	return &Owner{instance: id}
}

type ownerKey struct{}

// WithOwner is ctx carrying owner, for Command and Interactive.
func WithOwner(ctx context.Context, owner *Owner) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

func ownerOf(ctx context.Context) *Owner {
	owner, _ := ctx.Value(ownerKey{}).(*Owner)
	return owner
}

// Close refuses every later Start, waits up to grace for the processes
// still running to be waited on, and says how many still were. It ends
// none of them: the caller cancels their contexts first, and Terminate and
// WaitDelay end them.
func (owner *Owner) Close(grace time.Duration) int {
	owner.mu.Lock()
	owner.closed = true
	if owner.running == 0 {
		owner.mu.Unlock()
		return 0
	}
	if owner.idle == nil {
		owner.idle = make(chan struct{})
	}
	idle := owner.idle
	owner.mu.Unlock()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-idle:
		return 0
	case <-timer.C:
		owner.mu.Lock()
		defer owner.mu.Unlock()
		return owner.running
	}
}

// Kill ends at once, with no time to stop on their own, the processes still
// running and any started later, other than sign-ins and cleanups. It is
// for a caller who will not wait out WaitDelay; the work each was doing
// still sees it end and records that.
func (owner *Owner) Kill() {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	owner.killed = true
	for command := range owner.live {
		_ = Kill(command.Cmd)
	}
}

// started keeps a command that started for Kill, or ends it when Kill has
// already been called.
func (owner *Owner) started(command *Cmd) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.killed {
		_ = Kill(command.Cmd)
		return
	}
	if owner.live == nil {
		owner.live = make(map[*Cmd]struct{})
	}
	owner.live[command] = struct{}{}
}

// add counts one more process, and refuses once the owner has closed
// unless force is set, for a cleanup.
func (owner *Owner) add(force bool) bool {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.closed && !force {
		return false
	}
	owner.running++
	return true
}

func (owner *Owner) remove(command *Cmd) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	delete(owner.live, command)
	owner.running--
	if owner.running == 0 && owner.idle != nil {
		close(owner.idle)
		owner.idle = nil
	}
}

// stderrCap is how much of standard error Output keeps for an ExitError.
// exec.Cmd's Output keeps a bounded part too.
const stderrCap = 32 << 10

// cappedBuffer keeps the first stderrCap bytes written to it and discards
// the rest, still reporting them as written. The buffer is a named field,
// not embedded: an embedded bytes.Buffer would promote ReadFrom, which
// io.Copy, and so exec's copy from the pipe, prefers over Write, and which
// would keep everything.
type cappedBuffer struct{ kept bytes.Buffer }

func (buffer *cappedBuffer) Write(data []byte) (int, error) {
	if room := stderrCap - buffer.kept.Len(); room > 0 {
		buffer.kept.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}

// Bytes is what the buffer kept.
func (buffer *cappedBuffer) Bytes() []byte { return buffer.kept.Bytes() }
