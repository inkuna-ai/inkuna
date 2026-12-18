package inkuna

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The desktop app reaches the engine only through internal/engine, which
// builds it, internal/desktop, which the page calls, and pkg/engine
// (docs/adr/014-desktop-engine-migration.md): none of its own code imports
// the service or the store, so nothing here can read or change past the
// engine.
func TestTheDesktopAppImportsNeitherTheServiceNorTheStore(t *testing.T) {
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
					t.Errorf("%s imports %s; reach it through internal/engine or pkg/engine", file, path)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no source files were checked")
	}
}
