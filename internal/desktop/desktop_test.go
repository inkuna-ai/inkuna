package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

type fakeDialogs struct {
	path    string
	titles  []string
	filters []FileFilter
}

func (dialogs *fakeDialogs) ChooseDirectory(title string) (string, error) {
	dialogs.titles = append(dialogs.titles, title)
	return dialogs.path, nil
}

func (dialogs *fakeDialogs) SaveFile(request SaveFileRequest) (string, error) {
	dialogs.titles = append(dialogs.titles, request.Title)
	dialogs.filters = append(dialogs.filters, request.Filters...)
	return dialogs.path, nil
}

func TestDialogBindingsRefuseWithoutAWindow(t *testing.T) {
	t.Parallel()
	adapter := New(nil, nil, engine.Capabilities{})
	if _, err := adapter.ChooseDirectory("Pick"); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("choose a directory: %v, want ErrNoWindow", err)
	}
	if _, err := adapter.SaveCSV("costs.csv", "a,b\n"); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("save a CSV: %v, want ErrNoWindow", err)
	}
	if _, err := adapter.SaveCheckLog("check"); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("save a check log: %v, want ErrNoWindow", err)
	}
}

func TestDialogBindingsUseTheDialogsGiven(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "costs.csv")
	dialogs := &fakeDialogs{path: target}
	adapter := New(dialogs, nil, engine.Capabilities{})

	if path, err := adapter.ChooseDirectory("Pick a repository"); err != nil || path != target {
		t.Fatalf("choose a directory: %q, %v", path, err)
	}
	if path, err := adapter.SaveCSV("costs.csv", "a,b\n"); err != nil || path != target {
		t.Fatalf("save a CSV: %q, %v", path, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "a,b\n" {
		t.Fatalf("the CSV saved is %q (%v)", data, err)
	}
	if want := []string{"Pick a repository", "Export CSV"}; !slices.Equal(dialogs.titles, want) {
		t.Fatalf("the dialogs were titled %q, want %q", dialogs.titles, want)
	}
	if len(dialogs.filters) != 1 || dialogs.filters[0].Pattern != "*.csv" {
		t.Fatalf("the save dialog offered %+v, want CSV files", dialogs.filters)
	}

	// A cancelled dialog writes nothing.
	dialogs.path = ""
	if path, err := adapter.SaveCSV("other.csv", "c\n"); err != nil || path != "" {
		t.Fatalf("a cancelled save: %q, %v", path, err)
	}
}

type stubExtension struct {
	name         string
	capabilities []extension.Capability
}

func (e stubExtension) Name() string { return e.name }
func (e stubExtension) Register(r extension.Registrar) error {
	for _, capability := range e.capabilities {
		r.Capability(capability)
	}
	return nil
}

func TestCapabilitiesUsesFallbackAndAttachedEngine(t *testing.T) {
	t.Parallel()
	fallback := engine.Capabilities{
		Product: engine.ProductInfo{Name: "Acme Desk", Version: "1.0.0"},
		Capabilities: []engine.Capability{
			{ID: "audit.records", Label: "Audit records", Extension: "audit"},
		},
	}
	adapter := New(nil, nil, fallback)
	if got := adapter.Capabilities(); !reflect.DeepEqual(got, fallback) {
		t.Fatalf("Capabilities before Attach = %+v, want %+v", got, fallback)
	}

	local, err := engine.Open(context.Background(), engine.Options{
		DataDir: t.TempDir(),
		Product: extension.Product{Name: "Acme Desk", Version: "1.0.0"},
		Extensions: []extension.Extension{
			stubExtension{
				name:         "audit",
				capabilities: []extension.Capability{{ID: "audit.records", Label: "Audit records"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(adapter, context.Background()) })

	Attach(adapter, local)
	if got := adapter.Capabilities(); !reflect.DeepEqual(got, fallback) {
		t.Fatalf("Capabilities after Attach = %+v, want %+v", got, fallback)
	}
}

func TestFailOpenSurfacesStartupError(t *testing.T) {
	t.Parallel()
	adapter := New(&fakeDialogs{path: filepath.Join(t.TempDir(), "out.log")}, nil, engine.Capabilities{
		Product: engine.ProductInfo{Name: "Inkuna", Version: "dev", Inkuna: true},
	})
	boom := errors.New("data directory locked")
	FailOpen(adapter, boom)
	if _, err := adapter.SaveCheckLog("check-1"); !errors.Is(err, boom) {
		t.Fatalf("SaveCheckLog after FailOpen = %v, want %v", err, boom)
	}
	if err := Close(adapter, context.Background()); err != nil {
		t.Fatalf("Close after FailOpen: %v", err)
	}
	if _, err := adapter.SaveCheckLog("check-1"); !errors.Is(err, engine.ErrClosed) {
		t.Fatalf("SaveCheckLog after Close = %v, want ErrClosed", err)
	}
}
