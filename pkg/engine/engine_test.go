package engine

import (
	"context"
	"errors"
	"testing"
)

// The public face opens and closes an engine as the internal one does, and
// a caller in another module can test for a taken data directory.
func TestOpenAndCloseAnEngine(t *testing.T) {
	t.Setenv("INKUNA_DATA_DIR", t.TempDir())
	t.Setenv("INKUNA_CONFIG", "")
	ctx := context.Background()
	engine, err := Open(ctx, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if second, err := Open(ctx, Options{}); !errors.Is(err, ErrDataDirInUse) || second != nil {
		t.Fatalf("a second engine on the directory: %v, %v; want ErrDataDirInUse", second, err)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("a second close: %v", err)
	}
}
