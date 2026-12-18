package engine

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/docs"
	"github.com/inkuna-ai/inkuna/internal/domain"
)

func TestThePublicDocTypesKeepTheViewsKeys(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ public, internal any }{
		{Docs{}, app.DocsView{}}, {DocFolder{}, docs.Folder{}}, {Doc{}, docs.Doc{}}, {DocLink{}, docs.Link{}},
		{DocContent{}, docs.Content{}}, {DocRead{}, domain.DocRead{}},
	} {
		public, internal := jsonKeys(reflect.TypeOf(pair.public)), jsonKeys(reflect.TypeOf(pair.internal))
		if !slices.Equal(public, internal) {
			t.Errorf("%T writes %v, the view's %T wrote %v", pair.public, public, pair.internal, internal)
		}
	}
}

// A project's docs and who read them read through *Local.
func TestDocsReadThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	project := ProjectID(offline.ProjectID)
	if _, err := local.Docs(ctx, project); err != nil {
		t.Fatalf("the project's docs: %v", err)
	}
	if _, err := local.DocContent(ctx, project, "no-such-doc.md"); err == nil {
		t.Fatal("a doc that does not exist was read")
	}
	if reads, err := local.DocReads(ctx, project, "no-such-doc.md"); err != nil || len(reads) != 0 {
		t.Fatalf("the reads of a doc nobody read = %+v %v", reads, err)
	}
	if _, err := local.Docs(ctx, "project-never"); err == nil {
		t.Fatal("the docs of a project that does not exist were read")
	}
}
