package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

const runManifestUsage = "usage: inkunactl run manifest [--patch FILE] RUN_ID"

// runRunManifest prints a run's manifest as JSON and, with --patch, writes
// the patch it names to a file first (docs/adr/022-run-manifest.md). It
// reads the database read-only, so it runs beside the app. Nothing is
// printed when the patch cannot be written, so a manifest that was printed
// always has its patch beside it.
func runRunManifest(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("run manifest", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	patchPath := flags.String("patch", "", "also write the run's patch to this file")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, runManifestUsage)
	}
	if flags.NArg() != 1 {
		return errors.New(runManifestUsage)
	}
	// Given but empty, as an unset variable in a script gives it, it would
	// otherwise be ignored and the patch missed only later.
	asked := false
	flags.Visit(func(given *flag.Flag) { asked = asked || given.Name == "patch" })
	if asked && *patchPath == "" {
		return fmt.Errorf("--patch needs a file\n%s", runManifestUsage)
	}
	runID := pkgengine.RunID(flags.Arg(0))
	dataDir, path, err := databasePath()
	if err != nil {
		return err
	}
	ctx := context.Background()
	reader, err := pkgengine.OpenReader(ctx, pkgengine.ReaderOptions{DataDir: dataDir})
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	manifest, err := reader.Manifest(ctx, runID)
	if errors.Is(err, pkgengine.ErrNotFound) {
		return fmt.Errorf("run %q was not found in %s", runID, path)
	}
	if err != nil {
		return fmt.Errorf("read the run's manifest: %w", err)
	}
	if asked {
		if err := writeRunPatch(ctx, reader, manifest, *patchPath); err != nil {
			return err
		}
	}
	return writeJSON(stdout, manifest)
}

// writeRunPatch writes the patch manifest names to path, whole or not at
// all: a file already there is replaced only by a patch that was checked.
func writeRunPatch(ctx context.Context, reader *pkgengine.Reader, manifest pkgengine.Manifest, path string) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".inkuna-patch-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	written, err := reader.Patch(ctx, manifest.Run, temporary)
	if closeErr := temporary.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("write %s: %w", path, closeErr)
	}
	if err != nil {
		return err
	}
	// A run still going can commit between the two reads.
	if manifest.Patch == nil || written.Head != manifest.Patch.Head {
		return fmt.Errorf("run %s committed again while its manifest was read; run the command again", manifest.Run)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
