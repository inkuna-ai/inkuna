package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Secrets and the TypeSafe key, which the engine keeps in the OS keychain
// or the secret store an extension registered, never in inkuna.yaml or
// SQLite. They are on *Local: the keychain is this machine's
// (docs/adr/014-desktop-engine-migration.md). No method here returns a
// secret's value.
//
// A request cancelled before it starts does nothing; once a write starts it
// completes, so the keychain and inkuna.yaml never disagree halfway.

// SaveSecret stores a secret's value under name, and declares it in
// inkuna.yaml when it is new.
func (local *Local) SaveSecret(ctx context.Context, name, value string) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.SaveSecretOf(ctx, service, name, value)
		return err
	})
}

// DeleteSecret deletes a secret's value and keeps its declaration, so
// inkuna.yaml still says the secret is expected.
func (local *Local) DeleteSecret(ctx context.Context, name string) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.DeleteSecretOf(ctx, service, name)
		return err
	})
}

// RemoveSecretDeclaration forgets a secret entirely: its value, its
// declaration in inkuna.yaml, and every runtime that exported it.
func (local *Local) RemoveSecretDeclaration(ctx context.Context, name string) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.RemoveSecretDeclarationOf(ctx, service, name)
		return err
	})
}

// SaveTypeSafeKey stores the TypeSafe API key the orchestrator uses.
func (local *Local) SaveTypeSafeKey(ctx context.Context, value string) error {
	return local.configure(ctx, func(service *app.Service) error {
		_, err := app.SaveTypeSafeKeyOf(ctx, service, value)
		return err
	})
}

// configure runs change under an in-flight slot, unless ctx has already
// ended.
func (local *Local) configure(ctx context.Context, change func(*app.Service) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, release, err := local.service()
	if err != nil {
		return err
	}
	defer release()
	return publicError(change(service))
}
