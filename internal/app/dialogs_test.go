package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// fakeDialogs answers every dialog with path and records what it was asked.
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

// unstarted builds a service on its own data directory that reads nothing
// of the person's, with opts added.
func unstarted(t *testing.T, opts ...Option) *Service {
	t.Helper()
	dataDir := t.TempDir()
	configuration, err := config.FromFileIn(noEnvironment, dataDir, filepath.Join(dataDir, "inkuna.yaml"), false, config.DefaultFile())
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(dataDir, extension.Product{}, nil, append([]Option{
		WithConfiguration(configuration), WithSecrets(secrets.NewMemory()), WithEnvironment(noEnvironment),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Shutdown(service) })
	return service
}

func noEnvironment(string) string { return "" }

// The engine has no window: a binding that needs a dialog says so rather
// than failing some other way.
func TestDialogBindingsRefuseWithoutAWindow(t *testing.T) {
	t.Parallel()
	service := unstarted(t)
	if _, err := service.ChooseDirectory("Pick"); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("choose a directory: %v, want ErrNoWindow", err)
	}
	if _, err := service.SaveCSV("costs.csv", "a,b\n"); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("save a CSV: %v, want ErrNoWindow", err)
	}
	if _, err := service.SaveCheckLog("check"); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("save a check log: %v, want ErrNoWindow", err)
	}
}

func TestDialogBindingsUseTheDialogsGiven(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "costs.csv")
	dialogs := &fakeDialogs{path: target}
	service := unstarted(t, WithDialogs(dialogs))
	if path, err := service.ChooseDirectory("Pick a repository"); err != nil || path != target {
		t.Fatalf("choose a directory: %q, %v", path, err)
	}
	if path, err := service.SaveCSV("costs.csv", "a,b\n"); err != nil || path != target {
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
	if path, err := service.SaveCSV("other.csv", "c\n"); err != nil || path != "" {
		t.Fatalf("a cancelled save: %q, %v", path, err)
	}
}

func TestEventsGoToTheEmitterGiven(t *testing.T) {
	t.Parallel()
	var sent []string
	service := unstarted(t, WithEmitter(func(name string, _ any) { sent = append(sent, name) }))
	service.emit("runs:changed", nil)
	if !slices.Equal(sent, []string{"runs:changed"}) {
		t.Fatalf("sent %q, want the event", sent)
	}
	unstarted(t).emit("runs:changed", nil)
}
