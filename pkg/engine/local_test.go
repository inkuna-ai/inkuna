package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/inkuna-ai/inkuna/pkg/extension"
)

type capabilityExtension struct {
	name         string
	capabilities []extension.Capability
}

func (e capabilityExtension) Name() string { return e.name }
func (e capabilityExtension) Register(r extension.Registrar) error {
	for _, capability := range e.capabilities {
		r.Capability(capability)
	}
	return nil
}

func TestLocalCapabilitiesReportsProductAndExtensions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	local, err := Open(ctx, Options{
		DataDir: t.TempDir(),
		Product: extension.Product{Name: "Acme Desk", Version: "2.1.0"},
		Extensions: []extension.Extension{
			capabilityExtension{
				name:         "audit",
				capabilities: []extension.Capability{{ID: "audit.records", Label: "Audit records"}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close(ctx) })

	got := local.Capabilities()
	want := Capabilities{
		Product: ProductInfo{Name: "Acme Desk", Version: "2.1.0"},
		Capabilities: []Capability{
			{ID: "audit.records", Label: "Audit records", Extension: "audit"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Capabilities() = %+v, want %+v", got, want)
	}
}

func TestLocalStoredCheckLogHandlesNotFoundAndClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	local, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := local.StoredCheckLog(ctx, "missing-check"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("StoredCheckLog(missing) = %v, want ErrNotFound", err)
	}
	if err := local.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := local.StoredCheckLog(ctx, "missing-check"); !errors.Is(err, ErrClosed) {
		t.Fatalf("StoredCheckLog after Close = %v, want ErrClosed", err)
	}
}
