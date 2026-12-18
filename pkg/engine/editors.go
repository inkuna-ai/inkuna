package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// The editors, as view documents (docs/adr/015-view-documents.md): agent
// definitions, remote agents, the catalog, rules and the stage library, the
// docs graph, and the Dashboard. An edit takes the bytes its editor sends,
// in the shape of the document it edits, and answers with the document the
// editor shows next. A change is refused once its request has ended, and
// once it starts it completes.

// AgentsView reads the agents available to a project: the built-in,
// global, and repository definitions, merged by name.
func (local *Local) AgentsView(ctx context.Context, project ProjectID) (Document, error) {
	return local.document(ctx, DocumentAgents, func(service *app.Service) (any, error) {
		return app.AgentsOf(ctx, service, string(project))
	})
}

// ParseAgent checks the text of an agent's Markdown file and reads it as a
// definition, for importing one written elsewhere. Nothing is saved.
func (local *Local) ParseAgent(ctx context.Context, content string) (Document, error) {
	return local.document(ctx, DocumentAgentDefinition, func(service *app.Service) (any, error) {
		return app.ParseAgentOf(ctx, service, content)
	})
}

// SaveAgent checks definition, an agent definition document's body, and
// writes it as an agent of scope, "global" or "repository", and reads the
// agent as saved. When originalName differs and has a file in the scope,
// that file is removed once the new one is in place, which is how a rename
// is saved; a new or renamed agent never replaces one already there.
func (local *Local) SaveAgent(ctx context.Context, project ProjectID, scope, originalName string, definition []byte) (Document, error) {
	return local.document(ctx, DocumentAgent, func(service *app.Service) (any, error) {
		return app.SaveAgentOf(ctx, service, string(project), scope, originalName, string(definition))
	})
}

// RemoteAgentsView reads every connected remote agent, enabled or not.
func (local *Local) RemoteAgentsView(ctx context.Context) (Document, error) {
	return local.document(ctx, DocumentRemoteAgents, func(service *app.Service) (any, error) {
		return app.RemoteAgentsOf(ctx, service)
	})
}

// PreviewRemoteAgent fetches and checks the Agent Card at cardURL, for the
// person to review before connecting it. With existingName, the name of a
// connected agent, it also says what changed since that agent's card was
// pinned.
func (local *Local) PreviewRemoteAgent(ctx context.Context, cardURL, existingName string) (Document, error) {
	return local.document(ctx, DocumentRemoteAgentPreview, func(service *app.Service) (any, error) {
		return app.PreviewRemoteAgentOf(ctx, service, cardURL, existingName)
	})
}

// SaveRemoteAgent connects a remote agent, or changes one's settings, as
// request, the remote agent editor's request, says, and reads the remote
// agents next. A new agent, a new card URL, or a request that names a
// digest pins the card served now, and only if it is the card reviewed.
func (local *Local) SaveRemoteAgent(ctx context.Context, request []byte) (Document, error) {
	return local.document(ctx, DocumentRemoteAgents, func(service *app.Service) (any, error) {
		return app.SaveRemoteAgentOf(ctx, service, string(request))
	})
}

// CatalogView reads what the catalog offers to add: agents, skills, rules,
// shared stages, and groups, each with what it needs, its file's content,
// and where project, when one is given, and the global directories already
// have it, with what project's definition sources offer.
func (local *Local) CatalogView(ctx context.Context, project ProjectID) (Document, error) {
	return local.document(ctx, DocumentCatalog, func(service *app.Service) (any, error) {
		return app.CatalogItemsOf(ctx, service, string(project))
	})
}

// PreviewCatalogItem says what AddCatalogItem would do with the same
// arguments, or why it would refuse, and writes nothing.
func (local *Local) PreviewCatalogItem(ctx context.Context, project ProjectID, name, source string, global bool) (Document, error) {
	return local.document(ctx, DocumentCatalogResult, func(service *app.Service) (any, error) {
		return app.PreviewCatalogItemOf(ctx, service, string(project), name, source, global)
	})
}

// AddCatalogItem copies a catalog item, with every agent, skill, shared
// stage, and group it needs that is missing there, into project's .inkuna
// directory, or with global into this machine's global directories, and
// says what it wrote. source names a definition source the project has;
// empty is the built-in catalog.
func (local *Local) AddCatalogItem(ctx context.Context, project ProjectID, name, source string, global bool) (Document, error) {
	return local.document(ctx, DocumentCatalogResult, func(service *app.Service) (any, error) {
		return app.AddCatalogItemOf(ctx, service, string(project), name, source, global)
	})
}

// RulesView reads a project's effective rules, as the Rules editor edits
// them.
func (local *Local) RulesView(ctx context.Context, project ProjectID) (Document, error) {
	return local.document(ctx, DocumentRules, func(service *app.Service) (any, error) {
		return app.RulesOf(ctx, service, string(project))
	})
}

// SaveRules checks and writes document, a rules document as the Rules
// editor sends it, as project's rules, and reads them next.
func (local *Local) SaveRules(ctx context.Context, project ProjectID, document []byte) (Document, error) {
	return local.document(ctx, DocumentRules, func(service *app.Service) (any, error) {
		return app.SaveRulesOf(ctx, service, string(project), string(document))
	})
}

// StageLibraryView reads the shared stages and groups document, a rules
// document being edited, can use: the built-in and global ones, and its
// own, each with the flows that use it. document need not be valid yet.
func (local *Local) StageLibraryView(ctx context.Context, project ProjectID, document []byte) (Document, error) {
	return local.document(ctx, DocumentStageLibrary, func(service *app.Service) (any, error) {
		return app.StageLibraryOf(ctx, service, string(project), string(document))
	})
}

// CheckRules applies the checks a save does to document, a rules
// document, and says where the first mistake is; valid rules give an empty
// message. Nothing is saved.
func (local *Local) CheckRules(ctx context.Context, project ProjectID, document []byte) (Document, error) {
	return local.document(ctx, DocumentRulesCheck, func(service *app.Service) (any, error) {
		return app.CheckRulesOf(ctx, service, string(project), string(document))
	})
}

// ExpandRules reads document, a rules document, as planning sees it: every
// use expanded into plain stages that say where they came from. Rules that
// would not save are refused with the reason.
func (local *Local) ExpandRules(ctx context.Context, project ProjectID, document []byte) (Document, error) {
	return local.document(ctx, DocumentRulesDocument, func(service *app.Service) (any, error) {
		return app.ExpandRulesOf(ctx, service, string(project), string(document))
	})
}

// RulesFromYAML reads content, rules as .inkuna/rules.yaml holds them, as a
// rules document, checked as a save checks them.
func (local *Local) RulesFromYAML(ctx context.Context, project ProjectID, content string) (Document, error) {
	return local.document(ctx, DocumentRulesDocument, func(service *app.Service) (any, error) {
		return app.RulesFromYAMLOf(ctx, service, string(project), content)
	})
}

// RulesToYAML writes document, a rules document, as .inkuna/rules.yaml
// would hold it, or refuses it with the reason it would not save.
func (local *Local) RulesToYAML(ctx context.Context, project ProjectID, document []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	service, release, err := local.service()
	if err != nil {
		return "", err
	}
	defer release()
	content, err := app.RulesToYAMLOf(ctx, service, string(project), string(document))
	return content, publicError(err)
}

// SaveGlobalDefinition replaces the global definition name in file, one of
// this machine's stage library files, with definition, a shared stage or
// group as the stage library shows it, checked as the library checks it. A
// built-in definition, which has no file, is refused.
func (local *Local) SaveGlobalDefinition(ctx context.Context, file, name string, definition []byte) error {
	return local.configure(ctx, func(service *app.Service) error {
		return app.SaveGlobalDefinitionOf(ctx, service, file, name, string(definition))
	})
}

// DocGraphView reads how docs link to each other and to other projects, as
// the Docs view draws it, built from every project's docs. scope "project"
// keeps project's docs and every link to or from them; "all" keeps every
// project's.
func (local *Local) DocGraphView(ctx context.Context, project ProjectID, scope string) (Document, error) {
	return local.document(ctx, DocumentDocGraph, func(service *app.Service) (any, error) {
		return app.DocGraphOf(ctx, service, string(project), scope)
	})
}

// DashboardView reads the Dashboard: the projects, the checks of what the
// engine needs, the defaults, setup, and how many runs are active and how
// many questions wait for a person.
func (local *Local) DashboardView(ctx context.Context) (Document, error) {
	return local.document(ctx, DocumentDashboard, func(service *app.Service) (any, error) {
		return app.DashboardOf(ctx, service)
	})
}
