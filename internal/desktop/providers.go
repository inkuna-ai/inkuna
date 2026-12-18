package desktop

import (
	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Provider sign-ins, runtime probes, and the person's own MCP servers go
// through *Local's public methods. A runtime's entry is part of inkuna.yaml,
// which the lent service serves until #148 (docs/adr/014-desktop-engine-migration.md).

// Runtimes lists every runtime: the built-ins and those inkuna.yaml declares.
func (app *App) Runtimes() ([]service.RuntimeView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.RuntimesOf(ctx, lent)
}

// SaveRuntime writes a runtime's entry to inkuna.yaml.
func (app *App) SaveRuntime(name, runtimeJSON string) ([]service.RuntimeView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.SaveRuntimeOf(ctx, lent, name, runtimeJSON)
}

// DeleteRuntime removes a runtime's entry, which resets a built-in.
func (app *App) DeleteRuntime(name string) ([]service.RuntimeView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.DeleteRuntimeOf(ctx, lent, name)
}

// TestRuntime says whether a runtime's CLI is there.
func (app *App) TestRuntime(name string) (engine.RuntimeTest, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.RuntimeTest{}, err
	}
	test, err := local.TestRuntime(ctx, name)
	return test, forView(err)
}

// AuthenticationStatus reads whether the engine is signed in to each
// provider.
func (app *App) AuthenticationStatus() (engine.Authentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.Authentication{}, err
	}
	status, err := local.Authentication(ctx)
	return status, forView(err)
}

// AuthenticateClaude signs in to Claude through Claude Code.
func (app *App) AuthenticateClaude() (engine.ProviderAuthentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProviderAuthentication{}, err
	}
	signed, err := local.AuthenticateClaude(ctx)
	return signed, forView(err)
}

// AuthenticateGitHub signs in to GitHub through the GitHub CLI.
func (app *App) AuthenticateGitHub() (engine.ProviderAuthentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProviderAuthentication{}, err
	}
	signed, err := local.AuthenticateGitHub(ctx)
	return signed, forView(err)
}

// AuthenticateLinear checks a Linear API key and keeps it in the keychain.
func (app *App) AuthenticateLinear(apiKey string) (engine.ProviderAuthentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProviderAuthentication{}, err
	}
	signed, err := local.AuthenticateLinear(ctx, apiKey)
	return signed, forView(err)
}

// ForgetLinearAuthentication deletes the Linear API key.
func (app *App) ForgetLinearAuthentication() (engine.ProviderAuthentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProviderAuthentication{}, err
	}
	forgotten, err := local.ForgetLinearAuthentication(ctx)
	return forgotten, forView(err)
}

// ListUserMCPServers lists the MCP servers set up in a runtime's own CLI.
func (app *App) ListUserMCPServers(name string) ([]engine.UserServer, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	servers, err := local.UserServers(ctx, name)
	return servers, forView(err)
}

// SignInUserMCPServer has a runtime's CLI sign in to one of those servers.
func (app *App) SignInUserMCPServer(runtimeName, server string) error {
	local, ctx, err := app.engine()
	if err != nil {
		return err
	}
	return forView(local.SignInUserServer(ctx, runtimeName, server))
}
