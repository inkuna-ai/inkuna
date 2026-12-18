package engine

import (
	"context"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/docs"
)

// A project's own docs, as the frontmatter contract in docs/docs-index.md
// describes them, and which runs' agents read which of them. They are on
// *Local: the docs are in a repository on this machine
// (docs/adr/014-desktop-engine-migration.md). How docs link to each other,
// as a graph the Docs view draws, is the desktop's to shape.

// Docs is a project's docs directory as a tree of folders.
type Docs struct {
	// Path is the docs directory, empty when the project has none.
	Path string    `json:"path"`
	Tree DocFolder `json:"tree"`
}

// DocFolder is a folder of a docs tree.
type DocFolder struct {
	Name    string      `json:"name"`
	Path    string      `json:"path"`
	Folders []DocFolder `json:"folders"`
	Docs    []Doc       `json:"docs"`
}

// Doc is one doc and its frontmatter.
type Doc struct {
	Path        string   `json:"path"`
	Title       string   `json:"title"`
	LastUpdated string   `json:"lastUpdated"`
	Author      string   `json:"author"`
	Tags        []string `json:"tags"`
	// Status is draft, current, or deprecated.
	Status string `json:"status"`
	// Problems are where the doc breaks the frontmatter contract.
	Problems []string  `json:"problems,omitempty"`
	Links    []DocLink `json:"links,omitempty"`
}

// DocLink is a link from a doc: to another doc by Path, or out by URL.
type DocLink struct {
	Kind string `json:"kind"`
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
}

// DocContent is a doc with its Markdown.
type DocContent struct {
	Doc      Doc    `json:"doc"`
	Markdown string `json:"markdown"`
}

// DocRead is a stage's agent opening a doc during a run.
type DocRead struct {
	TaskID    string `json:"taskId"`
	StepID    string `json:"stepId"`
	RunID     string `json:"runId"`
	ProjectID string `json:"projectId"`
	Agent     string `json:"agent"`
	Runtime   string `json:"runtime"`
	DocsDir   string `json:"docsDir"`
	DocPath   string `json:"docPath"`
	// Tool is the tool the agent opened it with.
	Tool     string    `json:"tool"`
	OpenedAt time.Time `json:"openedAt"`
}

// Docs reads a project's docs directory as a tree.
func (local *Local) Docs(ctx context.Context, project ProjectID) (Docs, error) {
	service, release, err := local.service()
	if err != nil {
		return Docs{}, err
	}
	defer release()
	view, err := app.DocsOf(ctx, service, string(project))
	if err != nil {
		return Docs{}, publicError(err)
	}
	return Docs{Path: view.Path, Tree: docFolderOf(view.Tree)}, nil
}

// DocContent reads one of a project's docs, by its path in the docs
// directory.
func (local *Local) DocContent(ctx context.Context, project ProjectID, path string) (DocContent, error) {
	service, release, err := local.service()
	if err != nil {
		return DocContent{}, err
	}
	defer release()
	content, err := app.DocContentOf(ctx, service, string(project), path)
	if err != nil {
		return DocContent{}, publicError(err)
	}
	return DocContent{Doc: docOf(content.Doc), Markdown: content.Markdown}, nil
}

// DocReads lists who read one of a project's docs, newest first: the task,
// stage, agent, and run of each read. path is under the docs directory as
// configured now, so reads made while it was elsewhere are not listed.
func (local *Local) DocReads(ctx context.Context, project ProjectID, path string) ([]DocRead, error) {
	service, release, err := local.service()
	if err != nil {
		return nil, err
	}
	defer release()
	reads, err := app.DocReadsOf(ctx, service, string(project), path)
	if err != nil {
		return nil, publicError(err)
	}
	public := make([]DocRead, 0, len(reads))
	for _, read := range reads {
		public = append(public, DocRead{
			TaskID: read.TaskID, StepID: read.StepID, RunID: read.RunID, ProjectID: read.ProjectID, Agent: read.Agent,
			Runtime: string(read.Runtime), DocsDir: read.DocsDir, DocPath: read.DocPath, Tool: read.Tool, OpenedAt: read.OpenedAt,
		})
	}
	return public, nil
}

func docFolderOf(folder docs.Folder) DocFolder {
	public := DocFolder{Name: folder.Name, Path: folder.Path, Folders: make([]DocFolder, 0, len(folder.Folders)), Docs: make([]Doc, 0, len(folder.Docs))}
	for _, child := range folder.Folders {
		public.Folders = append(public.Folders, docFolderOf(child))
	}
	for _, doc := range folder.Docs {
		public.Docs = append(public.Docs, docOf(doc))
	}
	return public
}

func docOf(doc docs.Doc) Doc {
	public := Doc{Path: doc.Path, Title: doc.Title, LastUpdated: doc.LastUpdated, Author: doc.Author, Tags: doc.Tags, Status: string(doc.Status), Problems: doc.Problems}
	for _, link := range doc.Links {
		public.Links = append(public.Links, DocLink{Kind: string(link.Kind), Path: link.Path, URL: link.URL})
	}
	return public
}
