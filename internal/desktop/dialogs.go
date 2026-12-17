package desktop

import (
	"errors"
	"os"
	"path/filepath"
)

// Dialogs opens the native desktop dialogs: a folder picker and a save dialog.
// Each returns the chosen path, or "" when the person cancels. Without a
// window (nil Dialogs), dialog bindings refuse with ErrNoWindow.
type Dialogs interface {
	ChooseDirectory(title string) (string, error)
	SaveFile(request SaveFileRequest) (string, error)
}

// SaveFileRequest describes a native save dialog.
type SaveFileRequest struct {
	Title           string
	DefaultFilename string
	Filters         []FileFilter
}

// FileFilter is one choice in a save dialog's file type list. Pattern is a
// semicolon-separated list of globs, such as "*.log;*.txt".
type FileFilter struct {
	DisplayName string
	Pattern     string
}

// ErrNoWindow is what a binding that opens a dialog returns when there is no
// desktop window to show a dialog in.
var ErrNoWindow = errors.New("this needs the Inkuna desktop app: there is no window to show a dialog in")

// writeExport replaces path with data through a temporary file beside it, so
// an export that fails part way leaves the file the user chose as it was.
func writeExport(path string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".inkuna-export-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	// CreateTemp makes the file private; an export is the user's own file.
	if err := os.Chmod(name, 0o644); err != nil {
		return err
	}
	return os.Rename(name, path)
}
