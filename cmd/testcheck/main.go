// Command testcheck fails when a Go test package failed with no failed test.
//
// task test runs the Go tests with gotestsum, which runs a failed test once
// more and passes when it then passes. A package that fails with no failed
// test, such as one whose test binary go test killed after its timeout
// before any test started, or whose TestMain exited, leaves gotestsum no
// test to run again. It reruns the package with no test selected instead,
// that run passes, and so would task test (#55). testcheck reads the events
// gotestsum kept and fails naming each such package.
// .github/scripts/test-summary.sh applies the same rule to CI's run summary.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	report := flag.String("report", filepath.Join("reports", "go-test.json"), "the go test -json events gotestsum's --jsonfile wrote")
	flag.Parse()
	failures, err := readReport(*report)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testcheck:", err)
		os.Exit(1)
	}
	if len(failures) == 0 {
		return
	}
	for _, failure := range failures {
		fmt.Fprintf(os.Stderr, "testcheck: %s failed with no failed test: %s\n", failure.Package, failure.Reason)
	}
	fmt.Fprintf(os.Stderr, "testcheck: gotestsum had no failed test to run again, so it ran the package with none selected and counted that as a pass; the package's output is in %s\n", *report)
	os.Exit(1)
}

// packageFailure is a package that failed with no failed test.
type packageFailure struct {
	Package string
	// Reason is the line of the failed run's output that says why: go
	// test's "*** Test killed" line when it killed the test binary, or else
	// the first line the package printed.
	Reason string
}

func readReport(name string) ([]packageFailure, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("read the Go test events: %w", err)
	}
	defer func() { _ = file.Close() }()
	return packageFailures(file)
}

// packageFailures reads go test -json events, as gotestsum's --jsonfile keeps
// them with every rerun after the first run, and returns each package that
// had a run fail with no test failing in that run, sorted by package. A
// package's runs follow one another, so the events of one run are those
// since its last package-level end.
func packageFailures(events io.Reader) ([]packageFailure, error) {
	type event struct {
		Action, Package, Test, Output, OutputType string
		// FailedBuild names the package whose build failed, on the fail
		// event of a package that could not be tested because of it.
		FailedBuild string
	}
	type run struct {
		testFailed    bool
		killed, first string
	}
	runs := map[string]*run{}
	reasons := map[string]string{}
	decoder := json.NewDecoder(events)
	for {
		var next event
		if err := decoder.Decode(&next); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("read the Go test events: %w", err)
		}
		if next.Package == "" {
			continue
		}
		current := runs[next.Package]
		if current == nil {
			current = &run{}
			runs[next.Package] = current
		}
		switch {
		case next.Test != "":
			if next.Action == "fail" {
				current.testFailed = true
			}
		case next.Action == "output":
			line := strings.TrimRight(next.Output, "\r\n")
			switch {
			case next.OutputType == "frame" || strings.TrimSpace(line) == "":
			case strings.HasPrefix(line, "*** Test killed"):
				current.killed = line
			case current.first == "":
				current.first = line
			}
		case next.Action == "fail":
			if _, seen := reasons[next.Package]; !seen && !current.testFailed {
				reasons[next.Package] = reason(next.FailedBuild, current.killed, current.first)
			}
			delete(runs, next.Package)
		case next.Action == "pass", next.Action == "skip", next.Action == "start":
			delete(runs, next.Package)
		}
	}
	failures := make([]packageFailure, 0, len(reasons))
	for name, why := range reasons {
		failures = append(failures, packageFailure{Package: name, Reason: why})
	}
	slices.SortFunc(failures, func(a, b packageFailure) int { return strings.Compare(a.Package, b.Package) })
	return failures, nil
}

func reason(failedBuild, killed, first string) string {
	switch {
	case failedBuild != "":
		return "the build of " + failedBuild + " failed"
	case killed != "":
		return killed
	case first != "":
		return first
	default:
		return "it printed nothing"
	}
}
