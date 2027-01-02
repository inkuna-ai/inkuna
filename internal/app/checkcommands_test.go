package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/repository"
)

// sampleRepository writes files in a new git repository and inspects it as
// planning does.
func sampleRepository(t *testing.T, files map[string]string) repository.Profile {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init"}, {"add", "-A"}, {"commit", "--allow-empty", "-m", "initial"}} {
		if err := runGit(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := repository.Inspect(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

const (
	npmTested   = `{"scripts":{"test":"jest"}}`
	usesPytest  = "[project]\nname = \"s\"\nversion = \"0\"\n[dependency-groups]\ndev = [\"pytest\"]\n"
	cargoMember = "[package]\nname = \"s\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
)

func TestVerificationCommandsComeFromWhatTheRepositoryHolds(t *testing.T) {
	t.Parallel()
	python := "python3"
	if runtime.GOOS == "windows" {
		python = "python"
	}
	for name, test := range map[string]struct {
		files map[string]string
		want  [][]string
	}{
		"nothing known":             {map[string]string{"README.md": "hello"}, nil},
		"a Taskfile":                {map[string]string{"Taskfile.yml": "version: '3'\n", "go.mod": "module s\n"}, [][]string{{"task", "test"}}},
		"Go and npm, nested":        {map[string]string{"services/api/go.mod": "module s\n", "web/package.json": npmTested}, [][]string{{"go", "-C", "services/api", "test", "./..."}, {"npm", "--prefix", "web", "test"}}},
		"npm":                       {map[string]string{"package.json": npmTested}, [][]string{{"npm", "test"}}},
		"npm without a test script": {map[string]string{"package.json": `{"scripts":{"build":"tsc"}}`}, nil},
		"npm as init left it":       {map[string]string{"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`}, nil},
		"npm that is not JSON":      {map[string]string{"package.json": `{`}, nil},
		"Python":                    {map[string]string{"pyproject.toml": usesPytest}, [][]string{{python, "-m", "pytest"}}},
		"Python, nested":            {map[string]string{"api/pyproject.toml": usesPytest}, [][]string{{python, "-m", "pytest", "api"}}},
		"Python with a conftest":    {map[string]string{"pyproject.toml": "[project]\n", "tests/conftest.py": ""}, [][]string{{python, "-m", "pytest"}}},
		"Python without pytest":     {map[string]string{"pyproject.toml": "[project]\n"}, nil},
		"Python with uv":            {map[string]string{"pyproject.toml": usesPytest, "uv.lock": "", "libs/a/pyproject.toml": usesPytest}, [][]string{{"uv", "run", "pytest"}}},
		"Python with uv, nested":    {map[string]string{"api/pyproject.toml": usesPytest, "api/uv.lock": ""}, [][]string{{"uv", "--directory", "api", "run", "pytest"}}},
		"Python with Poetry":        {map[string]string{"pyproject.toml": usesPytest, "poetry.lock": ""}, [][]string{{"poetry", "run", "pytest"}}},
		"Rust":                      {map[string]string{"Cargo.toml": cargoMember}, [][]string{{"cargo", "test", "--workspace"}}},
		"a Rust workspace":          {map[string]string{"Cargo.toml": "[workspace]\n", "crates/a/Cargo.toml": cargoMember}, [][]string{{"cargo", "test", "--workspace"}}},
		"Rust crates side by side":  {map[string]string{"a/Cargo.toml": cargoMember, "b/Cargo.toml": cargoMember}, [][]string{{"cargo", "test", "--workspace", "--manifest-path", "a/Cargo.toml"}, {"cargo", "test", "--workspace", "--manifest-path", "b/Cargo.toml"}}},
		"Make":                      {map[string]string{"Makefile": "test:\n\ttrue\n", "lib/Makefile": "test:\n\ttrue\n"}, [][]string{{"make", "test"}}},
		"Make, nested":              {map[string]string{"src/Makefile": "test:\n\ttrue\n", "Makefile": "all:\n\ttrue\n"}, [][]string{{"make", "-C", "src", "test"}}},
		"Make beside Go":            {map[string]string{"Makefile": "test:\n\tgo test ./...\n", "go.mod": "module s\n"}, [][]string{{"go", "test", "./..."}}},
		"installed packages":        {map[string]string{"README.md": "", ".venv/lib/thing/pyproject.toml": usesPytest, "node_modules/a/package.json": npmTested}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := verificationCommands(sampleRepository(t, test.files)); !reflect.DeepEqual(got, test.want) {
				t.Errorf("commands = %v, want %v", got, test.want)
			}
		})
	}
}

func TestAMakefileIsReadForATestTarget(t *testing.T) {
	t.Parallel()
	for makefile, want := range map[string]bool{
		"test:\n\ttrue\n": true, "test: build\n": true, "test ::\n": true, "lint test:\n": true, "test lint: build\n": true, "all:\n\ttrue\n\ntest:": true,
		"": false, "test := 1\n": false, "test = a:b\n": false, "test ::= 1\n": false, "tests:\n": false, "unit-test:\n": false, "# test:\n": false, "\ttest: x\n": false, "all: test\n": false, ".PHONY: test\n": false,
	} {
		if got := makeTestTarget.MatchString(makefile); got != want {
			t.Errorf("%q has a test target = %v, want %v", makefile, got, want)
		}
	}
}

// Each command this machine has the program for is run on a small
// repository of its kind: it passes with a passing test and fails with a
// failing one.
func TestTheChosenCommandsTestASmallRepository(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		needs       []string
		files       map[string]string
		broken      string
		brokenFiles map[string]string
	}{
		"Rust": {[]string{"cargo"}, map[string]string{"Cargo.toml": cargoMember, "src/lib.rs": "#[test]\nfn works() { assert!(true) }\n"},
			"src/lib.rs", map[string]string{"src/lib.rs": "#[test]\nfn works() { assert!(false) }\n"}},
		"Make": {[]string{"make"}, map[string]string{"Makefile": "test:\n\tgit --version\n"},
			"Makefile", map[string]string{"Makefile": "test:\n\tgit no-such-command\n"}},
		"npm": {[]string{"npm", "node"}, map[string]string{"package.json": `{"scripts":{"test":"node check.js"}}`, "check.js": "process.exit(0)"},
			"check.js", map[string]string{"check.js": "process.exit(1)"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, program := range test.needs {
				if _, err := exec.LookPath(program); err != nil {
					t.Skipf("install %s to run its check on a sample repository", program)
				}
			}
			profile := sampleRepository(t, test.files)
			commands := verificationCommands(profile)
			if len(commands) != 1 {
				t.Fatalf("commands = %v, want one", commands)
			}
			check := func() ([]byte, error) {
				command := exec.CommandContext(t.Context(), commands[0][0], commands[0][1:]...)
				command.Dir = profile.Root
				return command.CombinedOutput()
			}
			if output, err := check(); err != nil {
				t.Fatalf("%v on passing tests: %v\n%s", commands[0], err, output)
			}
			if err := os.WriteFile(filepath.Join(profile.Root, filepath.FromSlash(test.broken)), []byte(test.brokenFiles[test.broken]), 0o644); err != nil {
				t.Fatal(err)
			}
			if output, err := check(); err == nil {
				t.Fatalf("%v passed on a failing test:\n%s", commands[0], output)
			}
		})
	}
}
