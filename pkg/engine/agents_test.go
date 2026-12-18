package engine

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
)

func TestThePublicAgentTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	public, internal := jsonKeys(reflect.TypeOf(AgentLocations{})), jsonKeys(reflect.TypeOf(app.AgentLocationsView{}))
	if !slices.Equal(public, internal) {
		t.Errorf("AgentLocations writes %v, the view's AgentLocationsView wrote %v", public, internal)
	}
}

// Where agents live reads through *Local, and a change to an agent or a
// remote agent that does not exist is refused.
func TestAgentsChangeThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	locations, err := local.AgentLocations(ctx, ProjectID(offline.ProjectID))
	if err != nil || locations.Repository == "" || locations.Global == "" {
		t.Fatalf("the agent locations = %+v %v", locations, err)
	}
	if err := local.DeleteAgent(ctx, ProjectID(offline.ProjectID), "repository", "no-such-agent"); err == nil {
		t.Fatal("an agent that does not exist was deleted")
	}
	if err := local.RepinRemoteAgent(ctx, "no-such-agent", "digest"); err == nil {
		t.Fatal("a remote agent that does not exist was re-pinned")
	}
	if err := local.SetRemoteAgentEnabled(ctx, "no-such-agent", false); err == nil {
		t.Fatal("a remote agent that does not exist was turned off")
	}
	if err := local.DeleteRemoteAgent(ctx, "no-such-agent"); err == nil {
		t.Fatal("a remote agent that does not exist was deleted")
	}
}
