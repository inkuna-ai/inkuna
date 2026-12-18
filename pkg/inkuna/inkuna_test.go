package inkuna

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/desktop"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/extension"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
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
	// Every binding the view calls is internal/desktop's, and Run binds
	// internal/app.Service no more (docs/adr/014-desktop-engine-migration.md),
	// so Wails writes it no bindings at all.
	if _, err := os.Stat("../../frontend/wailsjs/go/app/Service.d.ts"); err == nil {
		t.Error("internal/app.Service has bindings the page can call: Run binds it again; put the method on internal/desktop.App")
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

type embedderService struct{}

// Wails offers the page the desktop adapter and the embedder's own
// bindings, and never the service the engine runs on, whose types then
// reach none of the TypeScript Wails generates
// (docs/adr/014-desktop-engine-migration.md).
func TestRunBindsOnlyTheDesktopAdapterAndTheEmbeddersOwn(t *testing.T) {
	t.Parallel()
	adapter := desktop.New(nil, nil, pkgengine.Capabilities{})
	extra := &embedderService{}
	bound := bindings(adapter, []any{extra})
	if len(bound) != 2 || bound[0] != any(adapter) || bound[1] != any(extra) {
		t.Fatalf("Run binds %#v, want the adapter and the embedder's service", bound)
	}
	for _, binding := range bound {
		if _, ok := binding.(*app.Service); ok {
			t.Fatal("Run binds internal/app.Service")
		}
	}
	models, err := os.ReadFile("../../frontend/wailsjs/go/models.ts")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(models), "export namespace app {") {
		t.Error("the generated models hold internal/app types: a binding takes or returns one; give it a pkg/engine type or a document")
	}
}

// The dialog asking to upgrade without a backup defaults to not upgrading
// on every platform, offers both answers, and reads either platform's yes
// as upgrading and anything else as not.
func TestTheBackupDialogDefaultsToNotUpgrading(t *testing.T) {
	t.Parallel()
	reason := errors.New("no space left on device")
	for _, goos := range []string{"darwin", "windows", "linux"} {
		dialog := backupDialog(reason, goos)
		if dialog.Type != wailsruntime.QuestionDialog || !strings.Contains(dialog.Message, reason.Error()) {
			t.Errorf("%s: the dialog = %+v, want a question that says why", goos, dialog)
		}
		switch goos {
		case "darwin":
			if !slices.Equal(dialog.Buttons, []string{upgradeWithoutBackup, upgradeNotNow}) || dialog.DefaultButton != upgradeNotNow || dialog.CancelButton != upgradeNotNow {
				t.Errorf("darwin: the buttons = %v, default %q, cancel %q", dialog.Buttons, dialog.DefaultButton, dialog.CancelButton)
			}
		default:
			if dialog.Buttons != nil || dialog.DefaultButton != "No" {
				t.Errorf("%s: the buttons = %v, default %q; want Yes and No, defaulting to No", goos, dialog.Buttons, dialog.DefaultButton)
			}
		}
	}
	for answer, upgrades := range map[string]bool{upgradeWithoutBackup: true, "Yes": true, upgradeNotNow: false, "No": false, "": false, "Cancel": false} {
		if continuesWithoutBackup(answer) != upgrades {
			t.Errorf("the answer %q upgrades %v, want %v", answer, !upgrades, upgrades)
		}
	}
}
