// Package antigravity asks Antigravity's CLI, agy, whether it is signed in,
// and signs it in.
package antigravity

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/proc"
)

// Runner runs agy with the arguments given and returns what it printed.
type Runner interface {
	Run(context.Context, ...string) ([]byte, error)
}

// signInRunner is a Runner with its own way to run a sign-in, as CLI has.
type signInRunner interface {
	SignIn(context.Context, ...string) ([]byte, error)
}

// CLI is the agy on this machine.
type CLI struct {
	Binary string
	// Flags come before every command's own arguments.
	Flags []string
	// Directory is where a status check runs; empty is Inkuna's own.
	Directory string
	// Environment, when set, is all a status check sees, so that it answers
	// for a worker, which is not given the variables of the user's shell. A
	// sign-in always has Inkuna's own, which opening a browser can need.
	Environment []string
}

// AuthStatus is what agy says of its sign-in.
type AuthStatus struct {
	Authenticated bool
	// Account is who is signed in; empty with an API key.
	Account string
	// APIKey is set when agy uses a Gemini API key instead of an account.
	APIKey bool
	// Detail says why agy cannot reach a model, when it is not
	// Authenticated.
	Detail string
}

// notSignedIn is how agy's own words for being signed out begin.
const notSignedIn = "not signed in"

// SignedOut reports that signing in is what is missing, rather than, say,
// the API key the user's settings call for.
func (status AuthStatus) SignedOut() bool {
	return !status.Authenticated && SignInFixes(status.Detail)
}

// SignInFixes reports whether signing in clears up a Detail.
func SignInFixes(detail string) bool { return detail == notSignedIn }

// Run implements Runner.
func (cli CLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	return cli.run(ctx, args, func(ctx context.Context, path string, args ...string) *proc.Cmd {
		command := proc.Command(ctx, path, args...)
		command.Dir, command.Env = cli.Directory, cli.Environment
		return command
	})
}

// SignIn runs a command that opens the browser and waits for the person,
// so that ending it leaves the browser open (proc.Interactive).
func (cli CLI) SignIn(ctx context.Context, args ...string) ([]byte, error) {
	return cli.run(ctx, args, proc.Interactive)
}

func (cli CLI) run(ctx context.Context, args []string, command func(context.Context, string, ...string) *proc.Cmd) ([]byte, error) {
	binary := strings.TrimSpace(cli.Binary)
	if binary == "" {
		binary = "agy"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("find Antigravity: %w", err)
	}
	output, err := command(ctx, path, append(append([]string(nil), cli.Flags...), args...)...).CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("agy %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

// AuthenticationStatus asks agy whether it is signed in. agy exits 0 when it
// is and 1 when it is not, saying why; anything else is an error.
func AuthenticationStatus(ctx context.Context, runner Runner) (AuthStatus, error) {
	if runner == nil {
		return AuthStatus{}, errors.New("runner is required")
	}
	output, err := runner.Run(ctx, "login", "--status")
	line, _, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	line = strings.TrimSpace(line)
	if err != nil {
		// A check that ran out of time was stopped, which can look like
		// agy's own exit.
		if ctx.Err() != nil {
			return AuthStatus{}, fmt.Errorf("agy login --status: %w", ctx.Err())
		}
		var exited interface{ ExitCode() int }
		if !errors.As(err, &exited) || exited.ExitCode() != 1 {
			return AuthStatus{}, err
		}
		detail := strings.TrimPrefix(line, "Error: ")
		if detail == "" || strings.HasPrefix(detail, notSignedIn) {
			detail = notSignedIn
		}
		return AuthStatus{Detail: detail}, nil
	}
	status := AuthStatus{Authenticated: true, APIKey: strings.Contains(line, "API key")}
	// "Signed in as ada@example.com (Google OAuth)."
	if account, ok := strings.CutPrefix(line, "Signed in as "); ok {
		account, _, _ = strings.Cut(account, " (")
		status.Account = strings.TrimSuffix(strings.TrimSpace(account), ".")
	}
	return status, nil
}

// Authenticate signs in with agy's own sign-in, which opens the browser.
func Authenticate(ctx context.Context, runner Runner) (AuthStatus, error) {
	if runner == nil {
		return AuthStatus{}, errors.New("runner is required")
	}
	login := runner.Run
	if signer, ok := runner.(signInRunner); ok {
		login = signer.SignIn
	}
	if _, err := login(ctx, "login"); err != nil {
		return AuthStatus{}, fmt.Errorf("authenticate Antigravity: %w", err)
	}
	status, err := AuthenticationStatus(ctx, runner)
	if err != nil {
		return AuthStatus{}, err
	}
	if !status.Authenticated {
		return AuthStatus{}, errors.New("login completed without an authenticated session: " + status.Detail)
	}
	return status, nil
}
