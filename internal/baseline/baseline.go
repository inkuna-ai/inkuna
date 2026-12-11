// Package baseline records what one measured run of Inkuna's tests,
// benchmarks, and build produced: coverage per package, benchmark latency
// and allocations, the migrations and the run event schema, build
// checksums, known flaky tests, and the machine and toolchain they came
// from. Thresholds for pull requests are proposed from these numbers rather
// than guessed (docs/baseline.md). task baseline runs the measurements and
// cmd/baseline writes them.
package baseline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/seeded"
)

// FormatVersion is the version of baseline.json's shape.
const FormatVersion = 1

// CriticalPackages decide what runs and what it may touch: planning and
// staffing, the workflow engine and its bus, storage, the runtime contract,
// processes, secrets, worktrees and branches, and configuration. Every
// package's coverage is recorded; these are the ones docs/baseline.md
// proposes per-package thresholds for.
var CriticalPackages = []string{
	"internal/a2a",
	"internal/app",
	"internal/branching",
	"internal/config",
	"internal/domain",
	"internal/orchestrator",
	"internal/planner",
	"internal/proc",
	"internal/routing",
	"internal/rules",
	"internal/runtime",
	"internal/secrets",
	"internal/storage",
	"internal/workflow",
	"internal/worktree",
}

// Baseline is baseline.json.
type Baseline struct {
	Format     int       `json:"format"`
	RecordedAt string    `json:"recordedAt"`
	Source     Source    `json:"source"`
	Machine    Machine   `json:"machine"`
	Toolchain  Toolchain `json:"toolchain"`
	// Seed is the seed every benchmark's generated input comes from
	// (internal/testutil/seeded).
	Seed        uint64       `json:"seed"`
	Coverage    Coverage     `json:"coverage"`
	Benchmarks  []Benchmark  `json:"benchmarks"`
	Migrations  Migrations   `json:"migrations"`
	EventSchema EventSchema  `json:"eventSchema"`
	Artifacts   Artifacts    `json:"artifacts"`
	Flaky       []FlakyTest  `json:"flaky"`
	TestRun     TestRunTimes `json:"testRun"`
}

// Source is the commit the measurements ran on.
type Source struct {
	Commit string `json:"commit"`
	// Dirty is set when tracked files other than baseline/ had changes.
	Dirty bool `json:"dirty"`
	// Base is where the commit left origin/main, which outlives a branch's
	// commits once its pull request is squash-merged.
	Base string `json:"base"`
}

// Options says where Collect reads from.
type Options struct {
	// Root is the repository root.
	Root string
	// Reports is the directory task test writes its reports to.
	Reports string
	// Bench is the go test -bench output.
	Bench string
	// Now stamps RecordedAt.
	Now time.Time
}

// Directory is where baseline.json, the event schema, and the inputs the
// baseline is recorded with live, relative to the repository root.
const Directory = "baseline"

// SchemaFile is the run event schema's name in Directory.
const SchemaFile = "run-event.schema.json"

// Collect reads a finished measurement run and the repository's sources
// into a Baseline, with the run event schema it describes. It refuses a run
// whose test reports are incomplete, since the coverage would be wrong.
func Collect(ctx context.Context, options Options) (Baseline, []byte, error) {
	module, err := modulePath(options.Root)
	if err != nil {
		return Baseline{}, nil, err
	}
	result := Baseline{Format: FormatVersion, RecordedAt: options.Now.UTC().Format(time.RFC3339), Seed: seeded.Seed}
	if result.Source, err = readSource(ctx, options.Root); err != nil {
		return Baseline{}, nil, err
	}
	if result.Toolchain, err = readToolchain(ctx, options.Root); err != nil {
		return Baseline{}, nil, err
	}
	benchmarks, err := os.Open(options.Bench)
	if err != nil {
		return Baseline{}, nil, fmt.Errorf("read the benchmarks: %w", err)
	}
	defer func() { _ = benchmarks.Close() }()
	var cpu string
	if result.Benchmarks, cpu, err = ReadBenchmarks(benchmarks, module); err != nil {
		return Baseline{}, nil, fmt.Errorf("read the benchmarks: %w", err)
	}
	result.Machine = readMachine(ctx, cpu)
	if result.TestRun, err = readTestRunFile(filepath.Join(options.Reports, "go-test.json"), module); err != nil {
		return Baseline{}, nil, err
	}
	if result.Coverage, err = readCoverage(options.Reports, module, result.TestRun); err != nil {
		return Baseline{}, nil, err
	}
	if result.Migrations, err = readMigrations(options.Root); err != nil {
		return Baseline{}, nil, err
	}
	schema, info, err := GenerateEventSchema(options.Root)
	if err != nil {
		return Baseline{}, nil, err
	}
	result.EventSchema = info
	if result.Artifacts, err = readArtifacts(options.Root); err != nil {
		return Baseline{}, nil, err
	}
	if result.Flaky, err = ReadFlaky(filepath.Join(options.Root, Directory, "flaky.json")); err != nil {
		return Baseline{}, nil, err
	}
	return result, schema, nil
}

// Write replaces baseline.json and the event schema in directory, each
// written to a temporary file there first and renamed into place.
func Write(directory string, baseline Baseline, schema []byte) error {
	data, err := json.MarshalIndent(baseline, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the baseline: %w", err)
	}
	if err := writeAtomic(filepath.Join(directory, "baseline.json"), append(data, '\n')); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(directory, SchemaFile), schema)
}

// WriteEventSchema writes only the run event schema under root, for a
// change to domain.RunEvent between baselines. baseline.json keeps the
// checksum of the schema it was recorded against until the next one.
func WriteEventSchema(root string) error {
	schema, _, err := GenerateEventSchema(root)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(root, Directory, SchemaFile), schema)
}

func writeAtomic(path string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// modulePath is the module line of the root's go.mod.
func modulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("read go.mod: %w", err)
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if fields := bytes.Fields(line); len(fields) == 2 && string(fields[0]) == "module" {
			return string(fields[1]), nil
		}
	}
	return "", fmt.Errorf("go.mod has no module line")
}
