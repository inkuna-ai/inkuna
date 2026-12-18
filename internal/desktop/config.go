package desktop

import (
	"context"

	service "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/pkg/engine"
)

// Settings: inkuna.yaml as the settings form edits it, which the lent
// service serves until #148, and secrets and the TypeSafe key, which go
// through *Local's public methods. Each secret change answers with the
// configuration as the form shows it next (docs/adr/014-desktop-engine-migration.md).

// Configuration returns inkuna.yaml and the status of every declared
// secret. Secret values never leave the keychain.
func (app *App) Configuration() (service.ConfigurationView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.ConfigurationView{}, err
	}
	return service.ConfigurationOf(ctx, lent)
}

// ValidateConfiguration reports every problem SaveConfiguration would
// reject, keyed by field. Nothing is saved.
func (app *App) ValidateConfiguration(fileJSON string) ([]config.FieldError, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return nil, err
	}
	return service.ValidateConfigurationOf(ctx, lent, fileJSON)
}

// SaveConfiguration validates and writes inkuna.yaml, then reloads it.
func (app *App) SaveConfiguration(fileJSON string) (service.ConfigurationView, error) {
	_, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.ConfigurationView{}, err
	}
	return service.SaveConfigurationOf(ctx, lent, fileJSON)
}

// SaveSecret stores a secret's value, and declares it when it is new.
func (app *App) SaveSecret(name, value string) (service.ConfigurationView, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.SaveSecret(ctx, name, value)
	})
}

// DeleteSecret deletes a secret's value and keeps its declaration.
func (app *App) DeleteSecret(name string) (service.ConfigurationView, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.DeleteSecret(ctx, name)
	})
}

// RemoveSecretDeclaration forgets a secret entirely.
func (app *App) RemoveSecretDeclaration(name string) (service.ConfigurationView, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.RemoveSecretDeclaration(ctx, name)
	})
}

// SaveTypeSafeKey stores the TypeSafe API key.
func (app *App) SaveTypeSafeKey(value string) (service.ConfigurationView, error) {
	return app.configured(func(ctx context.Context, local *engine.Local) error {
		return local.SaveTypeSafeKey(ctx, value)
	})
}

// configured makes change through *Local, then reads the configuration as
// the settings form shows it.
func (app *App) configured(change func(context.Context, *engine.Local) error) (service.ConfigurationView, error) {
	local, ctx, lent, err := app.lentWithEngine()
	if err != nil {
		return service.ConfigurationView{}, err
	}
	if err := change(ctx, local); err != nil {
		return service.ConfigurationView{}, forView(err)
	}
	return service.ConfigurationOf(ctx, lent)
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
