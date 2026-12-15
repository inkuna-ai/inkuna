package inkuna

import (
	"context"
	"sync/atomic"

	"github.com/inkuna-ai/inkuna/internal/app"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// window gives the engine the desktop's dialogs and sends its change events
// to the view. Wails hands over the context both need only when the window
// starts, after the engine is built, so it is set then.
type window struct {
	ctx atomic.Pointer[context.Context]
}

// emit drops an event sent before the window started, which no page is
// listening for yet.
func (desktop *window) emit(name string, data any) {
	if ctx := desktop.ctx.Load(); ctx != nil {
		wailsruntime.EventsEmit(*ctx, name, data)
	}
}

func (desktop *window) ChooseDirectory(title string) (string, error) {
	ctx := desktop.ctx.Load()
	if ctx == nil {
		return "", app.ErrNoWindow
	}
	return wailsruntime.OpenDirectoryDialog(*ctx, wailsruntime.OpenDialogOptions{Title: title, CanCreateDirectories: true})
}

func (desktop *window) SaveFile(request app.SaveFileRequest) (string, error) {
	ctx := desktop.ctx.Load()
	if ctx == nil {
		return "", app.ErrNoWindow
	}
	filters := make([]wailsruntime.FileFilter, 0, len(request.Filters))
	for _, filter := range request.Filters {
		filters = append(filters, wailsruntime.FileFilter{DisplayName: filter.DisplayName, Pattern: filter.Pattern})
	}
	return wailsruntime.SaveFileDialog(*ctx, wailsruntime.SaveDialogOptions{
		Title: request.Title, DefaultFilename: request.DefaultFilename, CanCreateDirectories: true, Filters: filters,
	})
}
