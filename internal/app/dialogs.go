package app

import "errors"

// Dialogs opens the native dialogs some bindings need: a folder picker and a
// save dialog. The engine has no window, so the desktop supplies them
// (WithDialogs), and a service built without them refuses those bindings
// with ErrNoWindow. Each returns the chosen path, or "" when the person
// cancels.
type Dialogs interface {
	ChooseDirectory(title string) (string, error)
	SaveFile(request SaveFileRequest) (string, error)
}

// SaveFileRequest describes a save dialog.
type SaveFileRequest struct {
	Title           string
	DefaultFilename string
	Filters         []FileFilter
}

// FileFilter is one choice in a dialog's file type list. Pattern is a
// semicolon-separated list of globs, such as "*.log;*.txt".
type FileFilter struct {
	DisplayName string
	Pattern     string
}

// ErrNoWindow is what a binding that opens a dialog returns from a service
// with no window to open it in, such as inkunactl's.
var ErrNoWindow = errors.New("this needs the Inkuna desktop app: there is no window to show a dialog in")

func (service *Service) dialogsOrRefuse() (Dialogs, error) {
	if service.dialogs == nil {
		return nil, ErrNoWindow
	}
	return service.dialogs, nil
}
