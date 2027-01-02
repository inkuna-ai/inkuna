package desktop

import (
	"context"

	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Provider sign-ins, runtime probes, and the person's own MCP servers go
// through *Local's public methods. The runtimes, whose entries are part of
// inkuna.yaml, are a document *Local serves (docs/adr/015-view-documents.md).

// Runtimes lists every runtime: the built-ins and those inkuna.yaml declares.
func (app *App) Runtimes() (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.RuntimesView(ctx)
	})
}

// SaveRuntime writes a runtime's entry to inkuna.yaml.
func (app *App) SaveRuntime(name, runtimeJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.SaveRuntime(ctx, name, []byte(runtimeJSON))
	})
}

// DeleteRuntime removes a runtime's entry, which resets a built-in.
func (app *App) DeleteRuntime(name string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.DeleteRuntime(ctx, name)
	})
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

// AuthenticateAntigravity signs in to Antigravity through agy.
func (app *App) AuthenticateAntigravity() (engine.ProviderAuthentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProviderAuthentication{}, err
	}
	signed, err := local.AuthenticateAntigravity(ctx)
	return signed, forView(err)
}

// AuthenticateGrok signs in to Grok Build through grok.
func (app *App) AuthenticateGrok() (engine.ProviderAuthentication, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return engine.ProviderAuthentication{}, err
	}
	signed, err := local.AuthenticateGrok(ctx)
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
