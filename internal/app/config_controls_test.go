package app

import "github.com/inkuna-ai/inkuna/internal/config"

// Configuration, secrets, and the TypeSafe key as the service served them
// before they moved off it (docs/adr/014-desktop-engine-migration.md). They
// are kept here, for this package's tests, so Wails, which binds every
// exported method of Service, no longer offers them to the view.

var _ config.FieldError

func (service *Service) RemoveSecretDeclaration(name string) (ConfigurationView, error) {
	return RemoveSecretDeclarationOf(service.context(), service, name)
}

func (service *Service) Configuration() (ConfigurationView, error) {
	return ConfigurationOf(service.context(), service)
}

func (service *Service) ValidateConfiguration(fileJSON string) ([]config.FieldError, error) {
	return ValidateConfigurationOf(service.context(), service, fileJSON)
}

func (service *Service) SaveConfiguration(fileJSON string) (ConfigurationView, error) {
	return SaveConfigurationOf(service.context(), service, fileJSON)
}

func (service *Service) SaveSecret(name, value string) (ConfigurationView, error) {
	return SaveSecretOf(service.context(), service, name, value)
}

func (service *Service) DeleteSecret(name string) (ConfigurationView, error) {
	return DeleteSecretOf(service.context(), service, name)
}

func (service *Service) SaveTypeSafeKey(value string) (ConfigurationView, error) {
	return SaveTypeSafeKeyOf(service.context(), service, value)
}
