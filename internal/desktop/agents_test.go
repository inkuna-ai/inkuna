package desktop

import (
	"testing"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/app"
)

// Definitions, cards, and the catalog are documents *Local serves, and the
// changes that need none go through its public methods.
func TestAgentsGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, _ := attached(t)
	agents, err := as[[]app.AgentView](t)(adapter.Agents(offline.ProjectID))
	if err != nil || len(agents) == 0 {
		t.Fatalf("the agents = %d %v", len(agents), err)
	}
	if locations, err := adapter.AgentLocations(offline.ProjectID); err != nil || locations.Repository == "" {
		t.Fatalf("the agent locations = %+v %v", locations, err)
	}
	if _, err := as[agent.Definition](t)(adapter.ParseAgent("not a definition")); err == nil {
		t.Fatal("text that is no definition was read as one")
	}
	if err := adapter.DeleteAgent(offline.ProjectID, "repository", "no-such-agent"); err == nil {
		t.Fatal("an agent that does not exist was deleted")
	}
	if remote, err := as[[]app.RemoteAgentView](t)(adapter.RemoteAgents()); err != nil || len(remote) != 0 {
		t.Fatalf("the remote agents = %+v %v, want none", remote, err)
	}
	if _, err := as[[]app.RemoteAgentView](t)(adapter.DeleteRemoteAgent("no-such-agent")); err == nil {
		t.Fatal("a remote agent that does not exist was deleted")
	}
	if _, err := as[[]app.RemoteAgentView](t)(adapter.SetRemoteAgentEnabled("no-such-agent", true)); err == nil {
		t.Fatal("a remote agent that does not exist was turned on")
	}
	if _, err := as[app.CatalogListing](t)(adapter.CatalogItems(offline.ProjectID)); err != nil {
		t.Fatalf("the catalog: %v", err)
	}
}
