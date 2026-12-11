// Command baseline writes baseline/baseline.json and the run event schema
// from a finished measurement run. task baseline runs the tests, the build,
// and the benchmarks on CI's pinned Go first, then this (docs/baseline.md).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inkuna-ai/inkuna/internal/baseline"
)

func main() {
	root := flag.String("root", ".", "the repository root")
	reports := flag.String("reports", "reports", "the directory task test wrote its reports to")
	bench := flag.String("bench", filepath.Join("reports", "bench.txt"), "the go test -bench -benchmem output")
	schemaOnly := flag.Bool("schema", false, "write only the run event schema, after a change to domain.RunEvent, without measuring")
	flag.Parse()
	if *schemaOnly {
		if err := baseline.WriteEventSchema(*root); err != nil {
			fmt.Fprintln(os.Stderr, "baseline:", err)
			os.Exit(1)
		}
		return
	}
	recorded, schema, err := baseline.Collect(context.Background(), baseline.Options{Root: *root, Reports: *reports, Bench: *bench, Now: time.Now()})
	if err == nil {
		err = baseline.Write(filepath.Join(*root, baseline.Directory), recorded, schema)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "baseline:", err)
		os.Exit(1)
	}
	fmt.Printf("Recorded the baseline of %s on %s %s (%s): Go coverage %.1f%%, %d benchmarks, %d migrations, %d known flaky tests.\n",
		recorded.Source.Commit, recorded.Machine.OS, recorded.Machine.Arch, recorded.Machine.CPU,
		recorded.Coverage.GoTotal.Percent, len(recorded.Benchmarks), recorded.Migrations.Count, len(recorded.Flaky))
}
