package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// The providers an engine works with on this machine: whether it is signed
// in to Claude, Antigravity, Grok Build, GitHub, and Linear, whether a
// runtime's CLI is there, and the MCP servers a person set up in a runtime's
// own CLI. They are on *Local: the sign-ins and the CLIs are this machine's
// (docs/adr/014-desktop-engine-migration.md). No method here returns a
// credential.

// Authentication is whether the engine can act as the person on each
// provider.
type Authentication struct {
	GitHub      ProviderAuthentication `json:"github"`
	Claude      ProviderAuthentication `json:"claude"`
	Antigravity ProviderAuthentication `json:"antigravity"`
	Grok        ProviderAuthentication `json:"grok"`
	Linear      ProviderAuthentication `json:"linear"`
}

// ProviderAuthentication is one provider's sign-in.
type ProviderAuthentication struct {
	Provider      string `json:"provider"`
	Authenticated bool   `json:"authenticated"`
	Account       string `json:"account,omitempty"`
	Detail        string `json:"detail"`
	// Write says whether the credential can write to the tracker, for
	// GitHub and Linear once signed in.
	Write *WriteAccess `json:"write,omitempty"`
}

// WriteAccess is what a tracker credential may write.
type WriteAccess struct {
	// Status is can-write, partial, read-only, or unknown.
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// RuntimeTest is whether a runtime's CLI is there to run.
type RuntimeTest struct {
	Available bool   `json:"available"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// UserServer is an MCP server the person set up in a runtime's own CLI,
// as the CLI lists it. A worker starts one only when inkuna.yaml grants the
// runtime it by name.
type UserServer struct {
	Name string `json:"name"`
	// Source is where the CLI found it, such as its own config or a
	// connector of the signed-in account.
	Source string `json:"source,omitempty"`
	// Transport is stdio or http; URL is an http server's endpoint and
	// Command a stdio server's program, without its arguments.
	Transport string `json:"transport,omitempty"`
	URL       string `json:"url,omitempty"`
	Command   string `json:"command,omitempty"`
	// Status is what the CLI says of it now, and Detail why.
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	// SignIn says the CLI can sign in to it itself (SignInUserServer).
	SignIn bool `json:"signIn,omitempty"`
}

// Authentication reads whether the engine is signed in to each provider.
func (local *Local) Authentication(ctx context.Context) (Authentication, error) {
	service, release, err := local.service()
	if err != nil {
		return Authentication{}, err
	}
	defer release()
	view := app.AuthenticationStatusOf(ctx, service)
	return Authentication{GitHub: providerOf(view.GitHub), Claude: providerOf(view.Claude), Antigravity: providerOf(view.Antigravity), Grok: providerOf(view.Grok), Linear: providerOf(view.Linear)}, nil
}

// AuthenticateClaude signs in to Claude through Claude Code's own sign-in,
// which may open the person's browser.
func (local *Local) AuthenticateClaude(ctx context.Context) (ProviderAuthentication, error) {
	return local.authenticate(func(service *app.Service) (app.ProviderAuthenticationView, error) {
		return app.AuthenticateClaudeOf(ctx, service)
	})
}

// AuthenticateAntigravity signs in to Antigravity through agy's own sign-in,
// which may open the person's browser.
func (local *Local) AuthenticateAntigravity(ctx context.Context) (ProviderAuthentication, error) {
	return local.authenticate(func(service *app.Service) (app.ProviderAuthenticationView, error) {
		return app.AuthenticateAntigravityOf(ctx, service)
	})
}

// AuthenticateGrok signs in to Grok Build through grok's own sign-in, which
// may open the person's browser.
func (local *Local) AuthenticateGrok(ctx context.Context) (ProviderAuthentication, error) {
	return local.authenticate(func(service *app.Service) (app.ProviderAuthenticationView, error) {
		return app.AuthenticateGrokOf(ctx, service)
	})
}

// AuthenticateGitHub signs in to GitHub through the GitHub CLI's own
// sign-in, which may open the person's browser.
func (local *Local) AuthenticateGitHub(ctx context.Context) (ProviderAuthentication, error) {
	return local.authenticate(func(service *app.Service) (app.ProviderAuthenticationView, error) {
		return app.AuthenticateGitHubOf(ctx, service)
	})
}

// AuthenticateLinear checks a Linear API key and keeps it in the keychain.
func (local *Local) AuthenticateLinear(ctx context.Context, apiKey string) (ProviderAuthentication, error) {
	return local.authenticate(func(service *app.Service) (app.ProviderAuthenticationView, error) {
		return app.AuthenticateLinearOf(ctx, service, apiKey)
	})
}

// ForgetLinearAuthentication deletes the Linear API key the engine kept.
func (local *Local) ForgetLinearAuthentication(ctx context.Context) (ProviderAuthentication, error) {
	return local.authenticate(func(service *app.Service) (app.ProviderAuthenticationView, error) {
		return app.ForgetLinearAuthenticationOf(ctx, service), nil
	})
}

// TestRuntime says whether a runtime's CLI is there, where, and which
// version.
func (local *Local) TestRuntime(ctx context.Context, name string) (RuntimeTest, error) {
	service, release, err := local.service()
	if err != nil {
		return RuntimeTest{}, err
	}
	defer release()
	test, err := app.TestRuntimeOf(ctx, service, name)
	if err != nil {
		return RuntimeTest{}, publicError(err)
	}
	return RuntimeTest{Available: test.Available, Path: test.Path, Version: test.Version, Detail: test.Detail}, nil
}

// UserServers lists the MCP servers the person set up in a runtime's own
// CLI, as the CLI reports them now.
func (local *Local) UserServers(ctx context.Context, runtime string) ([]UserServer, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	servers, err := app.ListUserMCPServersOf(ctx, service, runtime)
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]UserServer, 0, len(servers))
	for _, server := range servers {
		public = append(public, UserServer{
			Name: server.Name, Source: server.Source, Transport: server.Transport, URL: server.URL, Command: server.Command,
			Status: server.Status, Detail: server.Detail, SignIn: server.SignIn,
		})
	}
	return public, nil
}

// SignInUserServer has a runtime's CLI sign in to one of the person's MCP
// servers, which may open their browser.
func (local *Local) SignInUserServer(ctx context.Context, runtime, server string) error {
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(app.SignInUserMCPServerOf(ctx, service, runtime, server))
}

func (local *Local) authenticate(sign func(*app.Service) (app.ProviderAuthenticationView, error)) (ProviderAuthentication, error) {
	service, release, err := local.service()
	if err != nil {
		return ProviderAuthentication{}, err
	}
	defer release()
	view, err := sign(service)
	if err != nil {
		return ProviderAuthentication{}, publicError(err)
	}
	return providerOf(view), nil
}

func providerOf(view app.ProviderAuthenticationView) ProviderAuthentication {
	public := ProviderAuthentication{Provider: view.Provider, Authenticated: view.Authenticated, Account: view.Account, Detail: view.Detail}
	if view.Write != nil {
		public.Write = &WriteAccess{Status: view.Write.Status, Detail: view.Write.Detail}
	}
	return public
}
