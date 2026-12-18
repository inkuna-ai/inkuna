package inkuna

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// Without assets Run must refuse before it touches the data directory or
// opens a window, so an embedding binary that forgot them fails at once and
// says what is missing.
func TestRunRefusesWithoutAssets(t *testing.T) {
	t.Setenv("INKUNA_DATA_DIR", t.TempDir())
	err := Run(Options{})
	if err == nil || !strings.Contains(err.Error(), "Options.Assets") {
		t.Fatalf("Run without assets: %v", err)
	}
}

// TestThePageCannotCallTheLifecycleMethods reads the bindings Wails
// generated, which CI regenerates and compares, so they are what the page
// gets. Wails binds every exported method of the bound types, so their
// lifecycle is functions instead: from the page, Shutdown or Close would end
// every run and close the store with the window still open.
func TestThePageCannotCallTheLifecycleMethods(t *testing.T) {
	// Every binding the view calls is internal/desktop's
	// (docs/adr/014-desktop-engine-migration.md), so internal/app.Service has
	// no method Wails binds, and Wails writes it no bindings at all. One
	// added to it would reach the page beside the desktop adapter's.
	if _, err := os.Stat("../../frontend/wailsjs/go/app/Service.d.ts"); err == nil {
		t.Error("internal/app.Service has an exported method the page can call; make it a function, or put it on internal/desktop.App")
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	desktopBindings, err := os.ReadFile("../../frontend/wailsjs/go/desktop/App.d.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"New", "Attach", "FailOpen", "Close", "Startup", "Shutdown"} {
		if strings.Contains(string(desktopBindings), "export function "+method+"(") {
			t.Errorf("the page can call desktop.App.%s", method)
		}
	}
}

func TestSetDockIconIgnoresNoIcon(t *testing.T) {
	setDockIcon(nil)
	setDockIcon([]byte{})
}

type named string

func (n named) Name() string                     { return string(n) }
func (named) Register(extension.Registrar) error { return nil }

// A build whose extensions Inkuna refuses must not open a window, and the
// error must say which extension to fix.
func TestRunRefusesDuplicateExtensionNames(t *testing.T) {
	t.Setenv("INKUNA_DATA_DIR", t.TempDir())
	err := Run(Options{
		Assets:     fstest.MapFS{"index.html": {Data: []byte("<html></html>")}},
		Extensions: []extension.Extension{named("audit"), named("audit")},
	})
	if err == nil || !strings.Contains(err.Error(), `run inkuna: register extensions: two extensions are named "audit"`) {
		t.Fatalf("Run with duplicate extensions: %v", err)
	}
}
