package desktop

import (
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// The Dashboard, the docs graph, and the docs read through *Local.
func TestDocsAndTheDashboardGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	offline, adapter, _ := attached(t)
	dashboard, err := as[app.Dashboard](t)(adapter.Dashboard())
	if err != nil || len(dashboard.Projects) == 0 {
		t.Fatalf("the dashboard = %+v %v", dashboard.Projects, err)
	}
	if _, err := adapter.Docs(offline.ProjectID); err != nil {
		t.Fatalf("the project's docs: %v", err)
	}
	if _, err := adapter.DocContent(offline.ProjectID, "no-such-doc.md"); err == nil {
		t.Fatal("a doc that does not exist was read")
	}
	if _, err := adapter.DocReads(offline.ProjectID, "no-such-doc.md"); err != nil {
		t.Fatalf("the reads of a doc: %v", err)
	}
	if _, err := as[app.DocGraphView](t)(adapter.DocGraph(offline.ProjectID, "all")); err != nil {
		t.Fatalf("the docs graph: %v", err)
	}
}
