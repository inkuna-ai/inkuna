package desktop

import "testing"

// Definitions, cards, and the catalog read through the lent service, and
// the changes that need none through *Local.
func TestAgentsGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, _ := attached(t)
	agents, err := adapter.Agents(offline.ProjectID)
	if err != nil || len(agents) == 0 {
		t.Fatalf("the agents = %d %v", len(agents), err)
	}
	if locations, err := adapter.AgentLocations(offline.ProjectID); err != nil || locations.Repository == "" {
		t.Fatalf("the agent locations = %+v %v", locations, err)
	}
	if _, err := adapter.ParseAgent("not a definition"); err == nil {
		t.Fatal("text that is no definition was read as one")
	}
	if err := adapter.DeleteAgent(offline.ProjectID, "repository", "no-such-agent"); err == nil {
		t.Fatal("an agent that does not exist was deleted")
	}
	if remote, err := adapter.RemoteAgents(); err != nil || len(remote) != 0 {
		t.Fatalf("the remote agents = %+v %v, want none", remote, err)
	}
	if _, err := adapter.DeleteRemoteAgent("no-such-agent"); err == nil {
		t.Fatal("a remote agent that does not exist was deleted")
	}
	if _, err := adapter.SetRemoteAgentEnabled("no-such-agent", true); err == nil {
		t.Fatal("a remote agent that does not exist was turned on")
	}
	if _, err := adapter.CatalogItems(offline.ProjectID); err != nil {
		t.Fatalf("the catalog: %v", err)
	}
}
