package engine

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
)

func TestThePublicProviderTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ public, internal any }{
		{Authentication{}, app.AuthenticationView{}}, {ProviderAuthentication{}, app.ProviderAuthenticationView{}},
		{WriteAccess{}, app.WriteAccessView{}}, {RuntimeTest{}, app.RuntimeTestView{}}, {UserServer{}, agentruntime.UserServer{}},
	} {
		public, internal := jsonKeys(reflect.TypeOf(pair.public)), jsonKeys(reflect.TypeOf(pair.internal))
		if !slices.Equal(public, internal) {
			t.Errorf("%T writes %v, the view's %T wrote %v", pair.public, public, pair.internal, internal)
		}
	}
}

// Sign-in status, a runtime's probe, and the person's MCP servers read
// through *Local; none starts a sign-in.
func TestProvidersAreReadThroughLocal(t *testing.T) {
	t.Parallel()
	_, local := offlineEngine(t)
	ctx := context.Background()
	status, err := local.Authentication(ctx)
	if err != nil || status.GitHub.Provider != "github" || status.Claude.Provider != "claude" || status.Linear.Provider != "linear" {
		t.Fatalf("the sign-ins = %+v %v", status, err)
	}
	if forgotten, err := local.ForgetLinearAuthentication(ctx); err != nil || forgotten.Provider != "linear" || forgotten.Authenticated {
		t.Fatalf("forgetting Linear = %+v %v", forgotten, err)
	}
	if _, err := local.TestRuntime(ctx, "no-such-runtime"); err == nil {
		t.Fatal("a runtime that is not declared was probed")
	}
	if _, err := local.UserServers(ctx, "no-such-runtime"); err == nil {
		t.Fatal("the MCP servers of a runtime that is not declared were listed")
	}
	if err := local.SignInUserServer(ctx, "no-such-runtime", "notes"); err == nil {
		t.Fatal("a sign-in went to a runtime that is not declared")
	}
}
