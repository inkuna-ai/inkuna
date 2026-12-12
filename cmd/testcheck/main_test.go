package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// testdata/go-test.json was recorded from gotestsum, with the flags task test
// passes it, over four packages: one that passed; one whose test failed and
// passed when run again; one whose TestMain hung before any test started, so
// go test killed it after its timeout and a minute; and one whose TestMain
// exited the first time. gotestsum reran the last two with no test selected,
// they passed, and it exited 0. The hung package's goroutine dump is cut to a
// few lines.
func TestPackagesThatFailedWithNoFailedTestAreNamed(t *testing.T) {
	failures, err := readReport(filepath.Join("testdata", "go-test.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []packageFailure{
		{Package: "github.com/inkuna-ai/inkuna/fixture/hang", Reason: "*** Test killed with quit: ran too long (1m1s)."},
		{Package: "github.com/inkuna-ai/inkuna/fixture/mainexit", Reason: "setup failed"},
	}
	if !reflect.DeepEqual(failures, want) {
		t.Fatalf("packageFailures = %+v, want %+v", failures, want)
	}
}

func TestPackageFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events string
		want   []packageFailure
	}{
		{
			name: "a test that failed both times is a failed test, not a package failure",
			events: `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p"}
{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p"}`,
		},
		{
			name: "a rerun that failed with no failed test is named, though the first run's test failed",
			events: `{"Action":"start","Package":"p"}
{"Action":"fail","Package":"p","Test":"TestA"}
{"Action":"fail","Package":"p"}
{"Action":"start","Package":"p"}
{"Action":"output","Package":"p","Output":"setup failed\n"}
{"Action":"output","Package":"p","Output":"FAIL\tp\t0.1s\n","OutputType":"frame"}
{"Action":"fail","Package":"p"}`,
			want: []packageFailure{{Package: "p", Reason: "setup failed"}},
		},
		{
			name: "another package's failed test does not cover this one",
			events: `{"Action":"start","Package":"p"}
{"Action":"start","Package":"q"}
{"Action":"fail","Package":"q","Test":"TestA"}
{"Action":"fail","Package":"p"}
{"Action":"fail","Package":"q"}`,
			want: []packageFailure{{Package: "p", Reason: "it printed nothing"}},
		},
		{
			name: "a build failure says so",
			events: `{"ImportPath":"p.test","Action":"build-output","Output":"p_test.go:3:1: syntax error\n"}
{"Action":"start","Package":"p"}
{"Action":"output","Package":"p","Output":"FAIL\tp [build failed]\n","OutputType":"frame"}
{"Action":"fail","Package":"p","FailedBuild":"p.test"}`,
			want: []packageFailure{{Package: "p", Reason: "the build of p.test failed"}},
		},
		{
			name: "packages with no test files pass",
			events: `{"Action":"start","Package":"p"}
{"Action":"output","Package":"p","Output":"?   \tp\t[no test files]\n","OutputType":"frame"}
{"Action":"skip","Package":"p"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failures, err := packageFailures(strings.NewReader(tc.events))
			if err != nil {
				t.Fatal(err)
			}
			if len(failures) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(failures, tc.want) {
				t.Fatalf("packageFailures = %+v, want %+v", failures, tc.want)
			}
		})
	}
}

func TestAReportThatIsNotJSONIsAnError(t *testing.T) {
	if _, err := packageFailures(strings.NewReader("ok  \tp\t0.1s\n")); err == nil {
		t.Fatal("packageFailures read go test's text output without an error")
	}
}

// CI's run summary applies the rule in jq, so it is held to the same
// fixture.
func TestTheRunSummaryNamesPackagesThatFailedWithNoFailedTest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the bash on a Windows PATH can be WSL's, which cannot run the script; Linux and macOS check it")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	script := filepath.Join("..", "..", ".github", "scripts", "test-summary.sh")
	command := exec.Command(bash, script, "testdata")
	command.Env = append(os.Environ(), "RUNNER_OS=test")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("test-summary.sh: %v\n%s", err, output)
	}
	summary := string(output)
	for _, want := range []string{
		"**Go:** 2 passed, 0 skipped, 0 failed, 1 flaky, 2 packages failed with no failed test.",
		"| `fixture/hang` | `*** Test killed with quit: ran too long (1m1s).` |",
		"| `fixture/mainexit` | `setup failed` |",
		"| `TestFlaky` | `fixture/flaky` |",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary does not contain %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "`fixture/passing`") {
		t.Errorf("the summary names a package that passed:\n%s", summary)
	}
}
