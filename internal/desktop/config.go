package desktop

import (
	"context"

	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Settings: inkuna.yaml as the settings form edits it, the configuration
// document *Local serves (docs/adr/015-view-documents.md), and secrets and
// the TypeSafe key, which go through *Local's public methods. Each secret
// change answers with the configuration as the form shows it next.
// Secret values never leave the keychain.

// Configuration returns inkuna.yaml and the status of every declared
// secret. Secret values never leave the keychain.
func (app *App) Configuration() (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.ConfigurationView(ctx)
	})
}

// ValidateConfiguration reports every problem SaveConfiguration would
// reject, keyed by field. Nothing is saved.
func (app *App) ValidateConfiguration(fileJSON string) ([]engine.FieldError, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, err
	}
	problems, err := local.ValidateConfiguration(ctx, []byte(fileJSON))
	return problems, forView(err)
}

// SaveConfiguration validates and writes inkuna.yaml, then reloads it.
func (app *App) SaveConfiguration(fileJSON string) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		return local.SaveConfiguration(ctx, []byte(fileJSON))
	})
}

// SaveSecret stores a secret's value, and declares it when it is new.
func (app *App) SaveSecret(name, value string) (any, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.SaveSecret(ctx, name, value)
	})
}

// DeleteSecret deletes a secret's value and keeps its declaration.
func (app *App) DeleteSecret(name string) (any, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.DeleteSecret(ctx, name)
	})
}

// RemoveSecretDeclaration forgets a secret entirely.
func (app *App) RemoveSecretDeclaration(name string) (any, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.RemoveSecretDeclaration(ctx, name)
	})
}

// SaveTypeSafeKey stores the TypeSafe API key.
func (app *App) SaveTypeSafeKey(value string) (any, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.SaveTypeSafeKey(ctx, value)
	})
}

// configured makes change through *Local, then reads the configuration as
// the settings form shows it.
func (app *App) configured(change func(context.Context, *engine.Local) error) (any, error) {
	return app.read(func(ctx context.Context, local *engine.Local) (engine.Document, error) {
		if err := change(ctx, local); err != nil {
			return engine.Document{}, err
		}
		return local.ConfigurationView(ctx)
	})
}

// lentWithEngine is the engine, its lifetime, and the lent service, or the
// error that keeps the screen from either.
func (app *App) lentWithEngine() (*engine.Local, context.Context, *service.Service, error) {
	local, ctx, err := app.engine()
	if err != nil {
		return nil, nil, nil, err
	}
	lent, err := app.service()
	if err != nil {
		return nil, nil, nil, err
	}
	return local, ctx, lent, nil
}
