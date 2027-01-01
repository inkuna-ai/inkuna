package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

// defaultCommandTimeout is --timeout when it is not given: long enough for
// any run someone means to wait for, so that a hung one still ends.
const defaultCommandTimeout = 24 * time.Hour

// defaultAnswerTimeout is --wait-timeout when neither it nor inkuna.yaml's
// timeouts.approval says.
const defaultAnswerTimeout = 15 * time.Minute

// stopReason is what stopped a command before its work was done.
type stopReason int

const (
	notStopped stopReason = iota
	// stoppedBySignal is Ctrl-C, a CI job's cancellation, or a closed
	// terminal.
	stoppedBySignal
	// stoppedByTimeout is --timeout.
	stoppedByTimeout
)

// stopper stops a command that changes state: at the first signal, or when
// --timeout expires, it asks the work to stop, and at the next signal it
// ends the workers at once (docs/adr/002-foreground-cli-runs.md). It listens
// from before the engine opens until after it closes, so no part of the
// command is ended with its workers left running.
type stopper struct {
	streams *workflowStreams
	timeout time.Duration
	// ctx ends when the command is stopped, for opening the engine and for
	// its operations, each of which then either made nothing or completes
	// and is answered.
	ctx    context.Context
	cancel context.CancelFunc
	// stopping is closed when the command is stopped.
	stopping chan struct{}
	// released ends the listening.
	released chan struct{}
	// notices are what say has yet to write, and noticed is closed once all
	// of them are written.
	notices chan string
	noticed chan struct{}

	mu     sync.Mutex
	reason stopReason
	forced bool
	// closeNow closes the engine with no time left; nil before it opens.
	closeNow func()
}

// noticeGrace is how long a stopped command waits for stderr to take what it
// says. Only a stderr nobody reads takes that long.
const noticeGrace = 5 * time.Second

// listen starts listening for what stops the command. The caller calls
// release once the engine is closed.
func (cmd workflowCommand) listen(streams *workflowStreams, timeout time.Duration) *stopper {
	s := &stopper{streams: streams, timeout: timeout, stopping: make(chan struct{}), released: make(chan struct{}), notices: make(chan string, 8), noticed: make(chan struct{})}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	relay, stopSignals := cmd.notifySignals()
	go func() {
		defer close(s.noticed)
		for notice := range s.notices {
			_ = streams.diagnostic("%s", notice)
		}
	}()
	go func() {
		// The listener alone says anything, so nothing is said after this.
		defer close(s.notices)
		defer stopSignals()
		var expired <-chan time.Time
		if timeout > 0 {
			expired = cmd.expiry(timeout)
		}
		for {
			select {
			case <-relay:
				if s.stop(stoppedBySignal) {
					continue
				}
				// Given back before the engine closes, so one more signal
				// ends this process should closing it hang.
				stopSignals()
				s.force()
				return
			case <-expired:
				s.stop(stoppedByTimeout)
			case <-s.released:
				return
			}
		}
	}()
	return s
}

// expiry is a channel that gets a value once limit is up.
func (cmd workflowCommand) expiry(limit time.Duration) <-chan time.Time {
	if cmd.after != nil {
		return cmd.after(limit)
	}
	return time.After(limit)
}

// release ends the listening, once what the stopper said is written or
// stderr has had its chance to take it.
func (s *stopper) release() {
	close(s.released)
	s.cancel()
	select {
	case <-s.noticed:
	case <-time.After(noticeGrace):
	}
}

// say writes a line to stderr without waiting for it: a stderr nobody
// reads, such as a full pipe, must not hold up stopping the command. Only
// the listener calls it, at most twice, so there is always room.
func (s *stopper) say(format string, args ...any) {
	select {
	case s.notices <- fmt.Sprintf(format, args...):
	default:
	}
}

// stop stops the command for reason, and reports false when it was stopped
// already.
func (s *stopper) stop(reason stopReason) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reason != notStopped {
		return false
	}
	s.reason = reason
	if reason == stoppedByTimeout {
		s.say("inkunactl: %v; stopping", s.timedOut())
	} else {
		s.say("inkunactl: stopping; press Ctrl-C again to end the workers at once")
	}
	s.cancel()
	close(s.stopping)
	s.streams.stopWaiting()
	return true
}

// force ends the workers at once by closing the engine with no time left.
// The run each was working on still ends cancelled, and is stored.
func (s *stopper) force() {
	s.mu.Lock()
	s.forced = true
	closeNow := s.closeNow
	s.mu.Unlock()
	s.say("inkunactl: ending the workers now")
	if closeNow != nil {
		closeNow()
	}
}

// open opens the command's engine, under the stopper.
func (s *stopper) open(cmd workflowCommand) (*pkgengine.Local, error) {
	local, err := cmd.openEngine(s.ctx)
	if err != nil {
		return nil, s.because(err)
	}
	closeNow := func() {
		expired, cancel := context.WithCancel(context.Background())
		cancel()
		_ = local.Close(expired)
	}
	s.mu.Lock()
	s.closeNow = closeNow
	forced := s.forced
	s.mu.Unlock()
	if forced {
		closeNow()
	}
	return local, nil
}

func (s *stopper) why() stopReason {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

func (s *stopper) wasForced() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forced
}

func (s *stopper) timedOut() error {
	return fmt.Errorf("the command's time limit of %s (--timeout) is up", s.timeout)
}

// stopped is the error of a command that was stopped, or nil: what a
// command checks before each step that would start something.
func (s *stopper) stopped() error {
	switch s.why() {
	case stoppedBySignal:
		return fmt.Errorf("stopped by a signal: %w", context.Canceled)
	case stoppedByTimeout:
		return waitTimeoutError{err: s.timedOut()}
	default:
		return nil
	}
}

// because is err, or why the command was stopped when that cut short what
// failed.
func (s *stopper) because(err error) error {
	if s.cutShort(err) {
		return s.stopped()
	}
	return err
}

// cutShort reports whether err comes of the command being stopped. Any
// failure then does, whatever it says, since a git or a database call ended
// by its context words that its own way; a refusal is the engine's answer
// either way.
func (s *stopper) cutShort(err error) bool {
	var refusal *pkgengine.Refusal
	return err != nil && s.why() != notStopped && !errors.As(err, &refusal)
}

// defineTimeout adds --timeout, which every command that waits takes.
func defineTimeout(set *flag.FlagSet, timeout *time.Duration) {
	set.DurationVar(timeout, "timeout", defaultCommandTimeout, "stop the command after this long")
}

// positiveTimeouts refuses a limit that is not one: every wait has a limit,
// so zero does not mean none.
func positiveTimeouts(set map[string]bool, limits map[string]time.Duration) error {
	for _, name := range []string{"timeout", "wait-timeout"} {
		if limit, known := limits[name]; known && set[name] && limit <= 0 {
			return usageError{err: fmt.Errorf("--%s is how long to wait, such as 30m: it must be more than zero", name)}
		}
	}
	return nil
}

// answerTimeout is how long a person is given to answer each prompt:
// --wait-timeout, else inkuna.yaml's timeouts.approval.
func (cmd workflowCommand) answerTimeout(given time.Duration) time.Duration {
	if given > 0 {
		return given
	}
	// A data directory given by a test has no configuration of the
	// person's to read.
	if cmd.dataDir == "" {
		if configuration, err := config.Load(); err == nil && configuration.ApprovalTimeout > 0 {
			return configuration.ApprovalTimeout
		}
	}
	return defaultAnswerTimeout
}
