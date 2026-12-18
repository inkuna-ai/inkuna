package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Agents and remote agents, as far as their changes need no definition or
// card: where definitions live, and deleting, enabling, and re-pinning
// them. They are on *Local: the definitions and inkuna.yaml are this
// machine's. Reading and saving the definitions, remote agents' cards, and
// the catalog stay on the lent service until #148 gives them public types
// (docs/adr/014-desktop-engine-migration.md).

// AgentLocations are the directories a project's agent definitions are read
// from and saved to.
type AgentLocations struct {
	// Repository is where the project's own definitions are saved, and
	// Global where those every project shares are.
	Repository string `json:"repository,omitempty"`
	Global     string `json:"global,omitempty"`
}

// AgentLocations says where a project's agent definitions are read from and
// saved to.
func (local *Local) AgentLocations(ctx context.Context, project ProjectID) (AgentLocations, error) {
	service, release, err := local.service()
	if err != nil {
		return AgentLocations{}, err
	}
	defer release()
	locations, err := app.AgentLocationsOf(ctx, service, string(project))
	if err != nil {
		return AgentLocations{}, publicError(err)
	}
	return AgentLocations{Repository: locations.Repository, Global: locations.Global}, nil
}

// DeleteAgent deletes an agent's definition from scope, repository or
// global, which brings back the layer below it, if any.
func (local *Local) DeleteAgent(ctx context.Context, project ProjectID, scope, name string) error {
	return local.configure(ctx, func(service *app.Service) error {
		return app.DeleteAgentOf(ctx, service, string(project), scope, name)
	})
}

// RepinRemoteAgent pins a remote agent to the card the person reviewed, by
// its digest; a card that changed since is refused.
func (local *Local) RepinRemoteAgent(ctx context.Context, name, reviewedDigest string) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.RepinRemoteAgentOf(ctx, service, name, reviewedDigest)
		return err
	})
}

// SetRemoteAgentEnabled turns a remote agent on or off for planning.
func (local *Local) SetRemoteAgentEnabled(ctx context.Context, name string, enabled bool) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.SetRemoteAgentEnabledOf(ctx, service, name, enabled)
		return err
	})
}

// DeleteRemoteAgent disconnects a remote agent. Its secret stays declared:
// other things may use it, and removing a secret is its own decision
// (RemoveSecretDeclaration).
func (local *Local) DeleteRemoteAgent(ctx context.Context, name string) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.DeleteRemoteAgentOf(ctx, service, name)
		return err
	})
}
