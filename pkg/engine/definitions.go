package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// The rules and the stage library are documents the desktop edits, which
// the lent service serves until #148 gives them public types
// (docs/adr/014-desktop-engine-migration.md). Who uses a definition in the
// global library needs none of them.

// DefinitionUser is a project whose flows use a global definition.
type DefinitionUser struct {
	Project    string `json:"project"`
	Repository string `json:"repository"`
	// Flows are the flows that use it, directly or through a group.
	Flows []string `json:"flows,omitempty"`
	// Problem is why the project's rules could not be read, when they
	// could not; they may use the definition.
	Problem string `json:"problem,omitempty"`
}

// GlobalDefinitionUsers lists the projects whose flows use the global
// library's definition name in file, so a person sees what an edit to it
// would change.
func (local *Local) GlobalDefinitionUsers(ctx context.Context, file, name string) ([]DefinitionUser, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	users, err := app.GlobalDefinitionUsersOf(ctx, service, file, name)
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]DefinitionUser, 0, len(users))
	for _, user := range users {
		public = append(public, DefinitionUser{Project: user.Project, Repository: user.Repository, Flows: user.Flows, Problem: user.Problem})
	}
	return public, nil
}
