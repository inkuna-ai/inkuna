// Package grok asks Grok Build's CLI, grok, whether the platform is supported
// and whether it is signed in, and signs it in.
package grok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/proc"
)

// ErrNotInstalled reports that the grok binary could not be found.
var ErrNotInstalled = errors.New("grok is not installed")

// APIKeyEnv is the environment variable Grok Build uses for API-key auth.
const APIKeyEnv = "XAI_API_KEY"

// Runner runs grok with the arguments given and returns what it printed.
type Runner interface {
	Run(context.Context, ...string) ([]byte, error)
}

// signInRunner is a Runner with its own way to run a sign-in, as CLI has.
type signInRunner interface {
	SignIn(context.Context, ...string) ([]byte, error)
}

// envLookup is implemented by a Runner that knows the environment a check runs
// in, so XAI_API_KEY can be recognized when grok whoami reports unauthenticated.
type envLookup interface {
	LookupEnv(name string) (string, bool)
}

// CLI is the grok on this machine.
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

// AuthStatus is what grok says of its sign-in.
type AuthStatus struct {
	Authenticated bool
	// Account is who is signed in; empty with an API key.
	Account string
	// APIKey is set when grok will authenticate with XAI_API_KEY instead of an
	// account session.
	APIKey bool
	// Detail says why grok cannot reach a model when it is not Authenticated.
	Detail string
}

const notSignedIn = "not signed in"

// SignedOut reports that signing in is what is missing, rather than an
// unsupported platform or another setup problem.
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

// LookupEnv reads name from CLI.Environment when set, or from the process
// environment otherwise.
func (cli CLI) LookupEnv(name string) (string, bool) {
	if cli.Environment == nil {
		return os.LookupEnv(name)
	}
	return lookupEnvList(cli.Environment, name)
}

func lookupEnvList(entries []string, name string) (string, bool) {
	prefix := name + "="
	found := false
	value := ""
	for _, entry := range entries {
		if rest, ok := strings.CutPrefix(entry, prefix); ok {
			value, found = rest, true
		}
	}
	return value, found
}

func (cli CLI) run(ctx context.Context, args []string, command func(context.Context, string, ...string) *proc.Cmd) ([]byte, error) {
	binary := strings.TrimSpace(cli.Binary)
	if binary == "" {
		binary = "grok"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("find Grok Build: %w: %w", ErrNotInstalled, err)
	}
	output, err := command(ctx, path, append(append([]string(nil), cli.Flags...), args...)...).CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("grok %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

var versionPattern = regexp.MustCompile(`\d+(?:\.\d+)+`)

// Version reads the installed Grok Build version from `grok version`.
func Version(ctx context.Context, runner Runner) (string, error) {
	if runner == nil {
		return "", errors.New("runner is required")
	}
	output, err := runner.Run(ctx, "version")
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("grok version: %w", ctx.Err())
		}
		return "", err
	}
	return versionPattern.FindString(string(output)), nil
}

type whoamiResponse struct {
	Status          string `json:"status"`
	IsAuthenticated *bool  `json:"isAuthenticated"`
	Message         string `json:"message"`
	UserInfo        *struct {
		Email     string `json:"email"`
		FirstName string `json:"firstName"`
		LastName  string `json:"lastName"`
	} `json:"userInfo"`
}

// AuthenticationStatus asks grok whether it is signed in. `grok whoami
// --format json` exits 0 whether signed in or signed out, so its JSON payload
// decides. Because `grok whoami` ignores XAI_API_KEY, a non-empty XAI_API_KEY
// in the runner's environment counts as API-key authentication once whoami
// succeeds.
func AuthenticationStatus(ctx context.Context, runner Runner) (AuthStatus, error) {
	if runner == nil {
		return AuthStatus{}, errors.New("runner is required")
	}
	output, err := runner.Run(ctx, "whoami", "--format", "json")
	if ctx.Err() != nil {
		return AuthStatus{}, fmt.Errorf("grok whoami --format json: %w", ctx.Err())
	}
	parsed, parseErr := parseWhoami(output)
	if err != nil {
		var exited interface{ ExitCode() int }
		if parseErr != nil || !errors.As(err, &exited) || exited.ExitCode() != 1 || parsed.authenticated() {
			return AuthStatus{}, err
		}
	} else if parseErr != nil {
		return AuthStatus{}, fmt.Errorf("parse grok whoami output: %w", parseErr)
	}
	if parsed.authenticated() {
		return AuthStatus{Authenticated: true, Account: parsed.account()}, nil
	}
	if hasAPIKey(runner) {
		return AuthStatus{Authenticated: true, APIKey: true}, nil
	}
	return AuthStatus{Detail: notSignedIn}, nil
}

func (response whoamiResponse) authenticated() bool {
	if response.IsAuthenticated != nil {
		return *response.IsAuthenticated
	}
	return strings.EqualFold(strings.TrimSpace(response.Status), "authenticated")
}

func (response whoamiResponse) account() string {
	if response.UserInfo == nil {
		return ""
	}
	if email := strings.TrimSpace(response.UserInfo.Email); email != "" {
		return email
	}
	return strings.TrimSpace(strings.TrimSpace(response.UserInfo.FirstName) + " " + strings.TrimSpace(response.UserInfo.LastName))
}

func parseWhoami(output []byte) (whoamiResponse, error) {
	trimmed := strings.TrimSpace(string(output))
	if trimmed == "" {
		return whoamiResponse{}, errors.New("empty output")
	}
	var parsed whoamiResponse
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		start, end := strings.IndexByte(trimmed, '{'), strings.LastIndexByte(trimmed, '}')
		if start < 0 || end <= start {
			return whoamiResponse{}, err
		}
		if err := json.Unmarshal([]byte(trimmed[start:end+1]), &parsed); err != nil {
			return whoamiResponse{}, err
		}
	}
	if parsed.IsAuthenticated == nil && strings.TrimSpace(parsed.Status) == "" {
		return whoamiResponse{}, errors.New("missing authentication fields")
	}
	return parsed, nil
}

func hasAPIKey(runner Runner) bool {
	lookup, ok := runner.(envLookup)
	if !ok {
		return false
	}
	value, ok := lookup.LookupEnv(APIKeyEnv)
	return ok && strings.TrimSpace(value) != ""
}

// Authenticate signs in with grok's own sign-in, which opens the browser.
func Authenticate(ctx context.Context, runner Runner) (AuthStatus, error) {
	if runner == nil {
		return AuthStatus{}, errors.New("runner is required")
	}
	login := runner.Run
	if signer, ok := runner.(signInRunner); ok {
		login = signer.SignIn
	}
	if _, err := login(ctx, "login"); err != nil {
		return AuthStatus{}, fmt.Errorf("authenticate Grok Build: %w", err)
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
