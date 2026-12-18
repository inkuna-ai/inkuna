package desktop

import (
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Runtimes, sign-ins, and probes read through *Local.
func TestProvidersGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	_, adapter, _ := attached(t)
	runtimes, err := as[[]app.RuntimeView](t)(adapter.Runtimes())
	if err != nil || len(runtimes) == 0 {
		t.Fatalf("the runtimes = %d %v", len(runtimes), err)
	}
	if status, err := adapter.AuthenticationStatus(); err != nil || status.Linear.Provider != "linear" {
		t.Fatalf("the sign-ins = %+v %v", status, err)
	}
	if forgotten, err := adapter.ForgetLinearAuthentication(); err != nil || forgotten.Authenticated {
		t.Fatalf("forgetting Linear = %+v %v", forgotten, err)
	}
	if _, err := adapter.TestRuntime("no-such-runtime"); err == nil {
		t.Fatal("a runtime that is not declared was probed")
	}
	if _, err := adapter.ListUserMCPServers("no-such-runtime"); err == nil {
		t.Fatal("the MCP servers of a runtime that is not declared were listed")
	}
	if err := adapter.SignInUserMCPServer("no-such-runtime", "notes"); err == nil {
		t.Fatal("a sign-in went to a runtime that is not declared")
	}
	if _, err := adapter.DeleteRuntime("no-such-runtime"); err == nil {
		t.Fatal("a runtime that is not declared was deleted")
	}
	if _, err := adapter.SaveRuntime("bad name!", `{}`); err == nil {
		t.Fatal("a runtime with an invalid name was saved")
	}
}
