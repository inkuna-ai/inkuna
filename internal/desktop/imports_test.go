package desktop

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The desktop reads and changes everything through pkg/engine
// (docs/adr/014-desktop-engine-migration.md, docs/adr/015-view-documents.md):
// none of its own code imports the service or the store, which would let a
// screen read past the engine. Its tests may, to read a document's body as
// the view type it was written from.
func TestTheDesktopImportsNeitherTheServiceNorTheStore(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"github.com/inkuna-ai/inkuna/internal/app", "github.com/inkuna-ai/inkuna/internal/storage"}
	checked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, banned := range forbidden {
				if path == banned || strings.HasPrefix(path, banned+"/") {
					t.Errorf("%s imports %s; read it through pkg/engine", file, path)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no desktop source files were checked")
	}
}
