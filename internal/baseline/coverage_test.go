package baseline

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const module = "github.com/inkuna-ai/inkuna"

// A block two test binaries both report counts once, covered when either
// ran it, and each package adds up its own blocks.
func TestReadGoCoverageCountsEachBlockOnce(t *testing.T) {
	t.Parallel()
	profile := `mode: atomic
github.com/inkuna-ai/inkuna/internal/storage/store.go:10.2,12.3 4 0
github.com/inkuna-ai/inkuna/internal/storage/store.go:10.2,12.3 4 7
github.com/inkuna-ai/inkuna/internal/storage/store.go:20.2,21.3 1 0
github.com/inkuna-ai/inkuna/internal/notify/notify.go:5.1,6.2 2 3
github.com/inkuna-ai/inkuna/main.go:3.1,4.2 3 0
`
	got, err := ReadGoCoverage(strings.NewReader(profile), module)
	if err != nil {
		t.Fatal(err)
	}
	want := []PackageCoverage{
		{Package: ".", Statements: 3, Covered: 0, Percent: 0},
		{Package: "internal/notify", Statements: 2, Covered: 2, Percent: 100},
		{Package: "internal/storage", Statements: 5, Covered: 4, Percent: 80, Critical: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestReadGoCoverageRefusesWhatIsNotAProfile(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"", "github.com/x/a.go:1.1,2.2 1 1\n", "mode: set\na.go:1.1,2.2 one 1\n", "mode: set\na.go:1.1,2.2 1\n"} {
		if _, err := ReadGoCoverage(strings.NewReader(profile), module); err == nil && profile != "" {
			t.Errorf("read %q without an error", profile)
		}
	}
}

// A test that failed and then passed when run again leaves its package
// with coverage; a package that failed with no failed test, as one whose
// binary timed out does, was rerun with nothing selected and has none.
func TestReadTestRunRefusesAPackageThatFailedWithNoFailedTest(t *testing.T) {
	t.Parallel()
	flakyThenPassed := `{"Action":"fail","Package":"github.com/inkuna-ai/inkuna/internal/a2a","Test":"TestEveryObserverIsToldInTheOrderRegistered"}
{"Action":"fail","Package":"github.com/inkuna-ai/inkuna/internal/a2a","Elapsed":4.5}
{"Action":"pass","Package":"github.com/inkuna-ai/inkuna/internal/a2a","Elapsed":0.4}
{"Action":"pass","Package":"github.com/inkuna-ai/inkuna","Elapsed":1.25}
`
	run, err := ReadTestRun(strings.NewReader(flakyThenPassed), module)
	if err != nil {
		t.Fatal(err)
	}
	if run.Packages != 2 || run.PackageSeconds != 1.7 || run.seconds["internal/a2a"] != 0.4 || run.seconds["."] != 1.25 {
		t.Fatalf("got %+v", run)
	}
	timedOut := `{"Action":"output","Package":"github.com/inkuna-ai/inkuna/internal/orchestrator","Output":"*** Test killed with quit: ran too long (11m0s).\n"}
{"Action":"fail","Package":"github.com/inkuna-ai/inkuna/internal/orchestrator","Elapsed":660}
{"Action":"pass","Package":"github.com/inkuna-ai/inkuna/internal/orchestrator","Elapsed":1.2}
`
	_, err = ReadTestRun(strings.NewReader(timedOut), module)
	if !errors.Is(err, ErrIncompleteRun) || !strings.Contains(err.Error(), "internal/orchestrator") {
		t.Fatalf("a timed-out package: %v", err)
	}
}

func TestReadFrontendCoverageNeedsEveryTotal(t *testing.T) {
	t.Parallel()
	got, err := ReadFrontendCoverage(strings.NewReader(`{"total":{"lines":{"pct":81.2},"statements":{"pct":80.5},"functions":{"pct":75},"branches":{"pct":70.1}}}`))
	if err != nil || got != (FrontendCoverage{Lines: 81.2, Statements: 80.5, Functions: 75, Branches: 70.1}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := ReadFrontendCoverage(strings.NewReader(`{"total":{"lines":{"pct":81.2}}}`)); err == nil {
		t.Fatal("read a summary without statements, functions, and branches")
	}
}
