package inkuna

import (
	"context"
	"runtime"
	"sync/atomic"

	"github.com/inkuna-ai/inkuna/internal/desktop"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// window gives the desktop adapter its native dialogs and sends change events
// to the view. Wails hands over the context both need only when the window
// starts, after the adapter is built, so it is set then.
type window struct {
	ctx atomic.Pointer[context.Context]
}

// emit drops an event sent before the window started, which no page is
// listening for yet.
func (win *window) emit(name string, data any) {
	if ctx := win.ctx.Load(); ctx != nil {
		wailsruntime.EventsEmit(*ctx, name, data)
	}
}

func (win *window) ChooseDirectory(title string) (string, error) {
	ctx := win.ctx.Load()
	if ctx == nil {
		return "", desktop.ErrNoWindow
	}
	return wailsruntime.OpenDirectoryDialog(*ctx, wailsruntime.OpenDialogOptions{Title: title, CanCreateDirectories: true})
}

func (win *window) SaveFile(request desktop.SaveFileRequest) (string, error) {
	ctx := win.ctx.Load()
	if ctx == nil {
		return "", desktop.ErrNoWindow
	}
	filters := make([]wailsruntime.FileFilter, 0, len(request.Filters))
	for _, filter := range request.Filters {
		filters = append(filters, wailsruntime.FileFilter{DisplayName: filter.DisplayName, Pattern: filter.Pattern})
	}
	return wailsruntime.SaveFileDialog(*ctx, wailsruntime.SaveDialogOptions{
		Title: request.Title, DefaultFilename: request.DefaultFilename, CanCreateDirectories: true, Filters: filters,
	})
}

// The buttons the dialog asking to upgrade without a backup offers on macOS.
// Windows and Linux show Yes and No instead, whatever buttons are asked for.
const (
	upgradeWithoutBackup = "Upgrade without a backup"
	upgradeNotNow        = "Don't upgrade now"
)

// migrateWithoutBackup asks the person whether to upgrade the database
// without the copy that could not be made, and says why. Not upgrading is
// the default, and without a window to ask in, it does not upgrade.
func (win *window) migrateWithoutBackup(reason error) bool {
	ctx := win.ctx.Load()
	if ctx == nil {
		return false
	}
	answer, err := wailsruntime.MessageDialog(*ctx, backupDialog(reason, runtime.GOOS))
	return err == nil && continuesWithoutBackup(answer)
}

// backupDialog is the question migrateWithoutBackup asks on goos. A
// question dialog is the only kind with two buttons on Windows and Linux,
// where Windows makes No the default only when the default is named "No".
func backupDialog(reason error, goos string) wailsruntime.MessageDialogOptions {
	options := wailsruntime.MessageDialogOptions{
		Type:  wailsruntime.QuestionDialog,
		Title: "Upgrade without a backup?",
		Message: "This version of Inkuna upgrades your data, and could not first save a copy of it: " + reason.Error() +
			"\n\nWithout a copy, you cannot go back to an older version of Inkuna. Upgrade anyway? If you don't, fix the problem, such as freeing disk space, and open Inkuna again.",
		DefaultButton: "No",
	}
	if goos == "darwin" {
		options.Buttons = []string{upgradeWithoutBackup, upgradeNotNow}
		options.DefaultButton, options.CancelButton = upgradeNotNow, upgradeNotNow
	}
	return options
}

// continuesWithoutBackup reads the answer to the dialog: the macOS button,
// or the Yes Windows and Linux show in its place.
func continuesWithoutBackup(answer string) bool {
	return answer == upgradeWithoutBackup || answer == "Yes"
}
