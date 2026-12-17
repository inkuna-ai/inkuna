package engine

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/app"
)

// Capabilities describes this build and the capabilities its extensions
// registered.
type Capabilities struct {
	Product      ProductInfo  `json:"product"`
	Capabilities []Capability `json:"capabilities"`
}

// ProductInfo names the app. Inkuna is true when the product is Inkuna itself
// rather than a binary that embeds it under its own name.
type ProductInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Inkuna  bool   `json:"inkuna"`
}

// Capability is one capability and the extension that registered it.
type Capability struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Extension string `json:"extension"`
}

// StoredCheckLog is a finished check's stored log content and suggested
// filename for exporting it.
type StoredCheckLog struct {
	Filename string `json:"filename"`
	Content  string `json:"content"`
}

// Capabilities returns the product and every capability registered in this
// engine build.
func (local *Local) Capabilities() Capabilities {
	view := app.CapabilitiesOf(local.engine.Service())
	capabilities := make([]Capability, 0, len(view.Capabilities))
	for _, capability := range view.Capabilities {
		capabilities = append(capabilities, Capability{
			ID:        capability.ID,
			Label:     capability.Label,
			Extension: capability.Extension,
		})
	}
	return Capabilities{
		Product: ProductInfo{
			Name:    view.Product.Name,
			Version: view.Product.Version,
			Inkuna:  view.Product.Inkuna,
		},
		Capabilities: capabilities,
	}
}

// StoredCheckLog reads a finished check's stored log content and suggested
// filename, or ErrClosed once Close has begun.
func (local *Local) StoredCheckLog(ctx context.Context, checkID string) (StoredCheckLog, error) {
	if _, release, err := local.acquireStore(); err != nil {
		return StoredCheckLog{}, err
	} else {
		defer release()
	}
	filename, content, err := app.StoredCheckLog(ctx, local.engine.Service(), checkID)
	if err != nil {
		return StoredCheckLog{}, notFound(err, "check "+checkID)
	}
	return StoredCheckLog{Filename: filename, Content: content}, nil
}
