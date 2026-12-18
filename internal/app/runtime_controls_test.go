package app

import agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"

// Runtimes, provider sign-ins, and the user's MCP servers as the service
// served them before they moved off it (docs/adr/014-desktop-engine-migration.md).
// They are kept here, for this package's tests, so Wails, which binds every
// exported method of Service, no longer offers them to the view.

var _ agentruntime.UserServer

func (service *Service) AuthenticationStatus() AuthenticationView {
	return AuthenticationStatusOf(service.context(), service)
}

func (service *Service) AuthenticateClaude() (ProviderAuthenticationView, error) {
	return AuthenticateClaudeOf(service.context(), service)
}

func (service *Service) AuthenticateGitHub() (ProviderAuthenticationView, error) {
	return AuthenticateGitHubOf(service.context(), service)
}

func (service *Service) AuthenticateLinear(apiKey string) (ProviderAuthenticationView, error) {
	return AuthenticateLinearOf(service.context(), service, apiKey)
}

func (service *Service) ForgetLinearAuthentication() ProviderAuthenticationView {
	return ForgetLinearAuthenticationOf(service.context(), service)
}

func (service *Service) Runtimes() ([]RuntimeView, error) {
	return RuntimesOf(service.context(), service)
}

func (service *Service) SaveRuntime(name, runtimeJSON string) ([]RuntimeView, error) {
	return SaveRuntimeOf(service.context(), service, name, runtimeJSON)
}

func (service *Service) DeleteRuntime(name string) ([]RuntimeView, error) {
	return DeleteRuntimeOf(service.context(), service, name)
}

func (service *Service) TestRuntime(name string) (RuntimeTestView, error) {
	return TestRuntimeOf(service.context(), service, name)
}

func (service *Service) ListUserMCPServers(name string) ([]agentruntime.UserServer, error) {
	return ListUserMCPServersOf(service.context(), service, name)
}

func (service *Service) SignInUserMCPServer(runtimeName, server string) error {
	return SignInUserMCPServerOf(service.context(), service, runtimeName, server)
}
