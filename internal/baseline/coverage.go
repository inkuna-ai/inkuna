package baseline

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Coverage is the Go coverage of every package and of the module, and the
// frontend's.
type Coverage struct {
	Go       []PackageCoverage `json:"go"`
	GoTotal  Total             `json:"goTotal"`
	Frontend FrontendCoverage  `json:"frontend"`
}

// PackageCoverage is one package's statement coverage. Package is relative
// to the module, "." for its root.
type PackageCoverage struct {
	Package    string  `json:"package"`
	Statements int     `json:"statements"`
	Covered    int     `json:"covered"`
	Percent    float64 `json:"percent"`
	Critical   bool    `json:"critical,omitempty"`
	// TestSeconds is how long the package's tests took, under the race
	// detector where task test uses it.
	TestSeconds float64 `json:"testSeconds,omitempty"`
}

// Total is statements covered across the module.
type Total struct {
	Statements int     `json:"statements"`
	Covered    int     `json:"covered"`
	Percent    float64 `json:"percent"`
}

// FrontendCoverage is Vitest's coverage summary of frontend/src, in percent.
type FrontendCoverage struct {
	Lines      float64 `json:"lines"`
	Statements float64 `json:"statements"`
	Functions  float64 `json:"functions"`
	Branches   float64 `json:"branches"`
}

// TestRunTimes is how long each package's tests took in the measured run.
type TestRunTimes struct {
	// PackageSeconds adds up every package's time. Packages run in
	// parallel, so it is more than the run's wall time.
	PackageSeconds float64 `json:"packageSeconds"`
	Packages       int     `json:"packages"`
	seconds        map[string]float64
}

func readCoverage(reports, module string, run TestRunTimes) (Coverage, error) {
	profile, err := os.Open(filepath.Join(reports, "go-coverage.out"))
	if err != nil {
		return Coverage{}, fmt.Errorf("read the Go coverage: %w", err)
	}
	defer func() { _ = profile.Close() }()
	packages, err := ReadGoCoverage(profile, module)
	if err != nil {
		return Coverage{}, fmt.Errorf("read the Go coverage: %w", err)
	}
	result := Coverage{Go: packages}
	for index := range result.Go {
		entry := &result.Go[index]
		entry.TestSeconds = round(run.seconds[entry.Package], 2)
		result.GoTotal.Statements += entry.Statements
		result.GoTotal.Covered += entry.Covered
	}
	result.GoTotal.Percent = percent(result.GoTotal.Covered, result.GoTotal.Statements)
	summary, err := os.Open(filepath.Join(reports, "frontend-coverage", "coverage-summary.json"))
	if err != nil {
		return Coverage{}, fmt.Errorf("read the frontend coverage: %w", err)
	}
	defer func() { _ = summary.Close() }()
	if result.Frontend, err = ReadFrontendCoverage(summary); err != nil {
		return Coverage{}, fmt.Errorf("read the frontend coverage: %w", err)
	}
	return result, nil
}

// ReadGoCoverage reads a text coverage profile, as go tool covdata textfmt
// writes it, into statement coverage per package, sorted by package. A
// block listed more than once, by several test binaries, counts once, and
// as covered when any of them ran it.
func ReadGoCoverage(profile io.Reader, module string) ([]PackageCoverage, error) {
	type block struct{ statements, count int }
	blocks := map[string]block{}
	scanner := bufio.NewScanner(profile)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			first = false
			if !strings.HasPrefix(line, "mode: ") {
				return nil, fmt.Errorf("the profile starts with %q, not a mode line", line)
			}
			continue
		}
		if line == "" {
			continue
		}
		// file.go:start.col,end.col statements count
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("malformed profile line %q", line)
		}
		statements, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, fmt.Errorf("malformed profile line %q", line)
		}
		count, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("malformed profile line %q", line)
		}
		seen := blocks[fields[0]]
		blocks[fields[0]] = block{statements: statements, count: max(seen.count, count)}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	// An empty profile is a run that wrote no coverage, not a module with
	// no statements.
	if first {
		return nil, errors.New("the profile is empty: it has no mode line")
	}
	totals := map[string]*PackageCoverage{}
	for key, block := range blocks {
		file, _, ok := strings.Cut(key, ":")
		if !ok {
			return nil, fmt.Errorf("malformed block %q", key)
		}
		name := relativePackage(path.Dir(file), module)
		entry := totals[name]
		if entry == nil {
			entry = &PackageCoverage{Package: name, Critical: slices.Contains(CriticalPackages, name)}
			totals[name] = entry
		}
		entry.Statements += block.statements
		if block.count > 0 {
			entry.Covered += block.statements
		}
	}
	result := make([]PackageCoverage, 0, len(totals))
	for _, entry := range totals {
		entry.Percent = percent(entry.Covered, entry.Statements)
		result = append(result, *entry)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Package < result[j].Package })
	return result, nil
}

// ReadFrontendCoverage reads Vitest's json-summary report.
func ReadFrontendCoverage(summary io.Reader) (FrontendCoverage, error) {
	type metric struct {
		Pct *float64 `json:"pct"`
	}
	var report struct {
		Total map[string]metric `json:"total"`
	}
	if err := json.NewDecoder(summary).Decode(&report); err != nil {
		return FrontendCoverage{}, err
	}
	value := func(name string) (float64, error) {
		if report.Total[name].Pct == nil {
			return 0, fmt.Errorf("the summary has no total %s", name)
		}
		return *report.Total[name].Pct, nil
	}
	var result FrontendCoverage
	var err error
	for name, target := range map[string]*float64{"lines": &result.Lines, "statements": &result.Statements, "functions": &result.Functions, "branches": &result.Branches} {
		if *target, err = value(name); err != nil {
			return FrontendCoverage{}, err
		}
	}
	return result, nil
}

// ErrIncompleteRun is returned for a test run whose reports cannot be
// trusted: a package failed without any of its tests failing, as when its
// binary timed out or crashed before a test reported. task test's rerun
// then runs none of its tests and passes it, with no coverage (#55).
var ErrIncompleteRun = errors.New("the test run is incomplete")

func readTestRunFile(name, module string) (TestRunTimes, error) {
	file, err := os.Open(name)
	if err != nil {
		return TestRunTimes{}, fmt.Errorf("read the Go test events: %w", err)
	}
	defer func() { _ = file.Close() }()
	return ReadTestRun(file, module)
}

// ReadTestRun reads go test -json events, as gotestsum's --jsonfile keeps
// them, into each package's test time, from the last run of the package.
// It returns ErrIncompleteRun when a package failed with no failed test.
func ReadTestRun(events io.Reader, module string) (TestRunTimes, error) {
	type event struct {
		Action  string
		Package string
		Test    string
		Elapsed float64
	}
	failedPackage, failedTest := map[string]bool{}, map[string]bool{}
	result := TestRunTimes{seconds: map[string]float64{}}
	decoder := json.NewDecoder(events)
	for {
		var next event
		if err := decoder.Decode(&next); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return TestRunTimes{}, fmt.Errorf("read the Go test events: %w", err)
		}
		name := relativePackage(next.Package, module)
		switch {
		case next.Action == "fail" && next.Test == "":
			failedPackage[name] = true
		case next.Action == "fail":
			failedTest[name] = true
		case next.Action == "pass" && next.Test == "":
			result.seconds[name] = next.Elapsed
		}
	}
	var incomplete []string
	for name := range failedPackage {
		if !failedTest[name] {
			incomplete = append(incomplete, name)
		}
	}
	if len(incomplete) > 0 {
		slices.Sort(incomplete)
		return TestRunTimes{}, fmt.Errorf("%w: %s failed with no failed test, so its coverage is missing; run task baseline again", ErrIncompleteRun, strings.Join(incomplete, ", "))
	}
	for _, seconds := range result.seconds {
		result.PackageSeconds += seconds
	}
	result.PackageSeconds = round(result.PackageSeconds, 1)
	result.Packages = len(result.seconds)
	return result, nil
}

func relativePackage(name, module string) string {
	if name == module {
		return "."
	}
	return strings.TrimPrefix(name, module+"/")
}

func percent(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return round(100*float64(part)/float64(whole), 1)
}

func round(value float64, places int) float64 {
	scale := math.Pow(10, float64(places))
	return math.Round(value*scale) / scale
}
