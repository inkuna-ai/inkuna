package app

import "github.com/inkuna-ai/inkuna/internal/rules"

// Rules, the stage library, and global definitions as the service served
// them before they moved off it (docs/adr/014-desktop-engine-migration.md).
// They are kept here, for this package's tests, so Wails, which binds every
// exported method of Service, no longer offers them to the view.

var _ rules.Document

func (service *Service) SaveRules(projectID, documentJSON string) (RulesView, error) {
	return SaveRulesOf(service.context(), service, projectID, documentJSON)
}

func (service *Service) RulesToYAML(projectID, documentJSON string) (string, error) {
	return RulesToYAMLOf(service.context(), service, projectID, documentJSON)
}

func (service *Service) RulesFromYAML(projectID, content string) (rules.Document, error) {
	return RulesFromYAMLOf(service.context(), service, projectID, content)
}

func (service *Service) StageLibrary(projectID, documentJSON string) (StageLibraryView, error) {
	return StageLibraryOf(service.context(), service, projectID, documentJSON)
}

func (service *Service) CheckRules(projectID, documentJSON string) (RulesProblem, error) {
	return CheckRulesOf(service.context(), service, projectID, documentJSON)
}

func (service *Service) ExpandRules(projectID, documentJSON string) (rules.Document, error) {
	return ExpandRulesOf(service.context(), service, projectID, documentJSON)
}

func (service *Service) GlobalDefinitionUsers(file, name string) ([]DefinitionUser, error) {
	return GlobalDefinitionUsersOf(service.context(), service, file, name)
}

func (service *Service) SaveGlobalDefinition(file, name, definitionJSON string) error {
	return SaveGlobalDefinitionOf(service.context(), service, file, name, definitionJSON)
}

func (service *Service) Rules(projectID string) (RulesView, error) {
	return RulesOf(service.context(), service, projectID)
}
