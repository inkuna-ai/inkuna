package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The files that hold Inkuna's version, as a release sets them, at 0.1.0.
var versionFiles = map[string]string{
	"wails.json":                 `{"name": "Inkuna", "info": {"productName": "Inkuna", "productVersion": "0.1.0"}}`,
	"frontend/package.json":      `{"name": "inkuna-frontend", "version": "0.1.0", "dependencies": {"react": "19.0.0"}}`,
	"frontend/package-lock.json": `{"name": "inkuna-frontend", "version": "0.1.0", "packages": {"": {"name": "inkuna-frontend", "version": "0.1.0"}, "node_modules/react": {"version": "19.0.0"}}}`,
	"main.go":                    "package main\n",
}

// git runs git in directory, failing the test with its output when it fails.
func git(t *testing.T, directory string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-c", "user.name=Inkuna Test", "-c", "user.email=inkuna@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	command.Dir = directory
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}

// A pull request that changes nothing but the version, the same in every
// file, skips CI's builds and tests, which run again on main and on the
// release's tag; a dependency upgrade, which changes the same files, a
// version that differs between them, and any other change do not.
func TestOnlyAVersionBumpSkipsCI(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the bash on a Windows PATH can be WSL's, which cannot run the script; Linux and macOS check it, and CI runs it on Linux")
	}
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("the version check needs %s, which this machine lacks; CI's Ubuntu runner has it", tool)
		}
	}
	script, err := filepath.Abs(".github/scripts/version-only.sh")
	if err != nil {
		t.Fatal(err)
	}
	bump := func(contents string) string { return strings.ReplaceAll(contents, `"0.1.0"`, `"0.2.0"`) }
	for name, test := range map[string]struct {
		change func(files map[string]string)
		want   string
	}{
		"a version bump": {func(files map[string]string) {
			for _, file := range []string{"wails.json", "frontend/package.json", "frontend/package-lock.json"} {
				files[file] = bump(files[file])
			}
		}, "true"},
		"a version bump of wails.json alone": {func(files map[string]string) {
			files["wails.json"] = bump(files["wails.json"])
		}, "false"},
		"a version bump the lockfile's root package misses": {func(files map[string]string) {
			files["wails.json"] = bump(files["wails.json"])
			files["frontend/package.json"] = bump(files["frontend/package.json"])
			files["frontend/package-lock.json"] = strings.Replace(files["frontend/package-lock.json"], `"version": "0.1.0"`, `"version": "0.2.0"`, 1)
		}, "false"},
		"a dependency upgrade": {func(files map[string]string) {
			files["frontend/package.json"] = strings.ReplaceAll(files["frontend/package.json"], "19.0.0", "19.1.0")
			files["frontend/package-lock.json"] = strings.ReplaceAll(files["frontend/package-lock.json"], "19.0.0", "19.1.0")
		}, "false"},
		"a version bump beside a dependency upgrade": {func(files map[string]string) {
			files["wails.json"] = bump(files["wails.json"])
			files["frontend/package-lock.json"] = strings.ReplaceAll(bump(files["frontend/package-lock.json"]), "19.0.0", "19.1.0")
		}, "false"},
		"a version bump beside a code change": {func(files map[string]string) {
			files["wails.json"] = bump(files["wails.json"])
			files["main.go"] += "// changed\n"
		}, "false"},
		"another setting in wails.json": {func(files map[string]string) {
			files["wails.json"] = strings.Replace(files["wails.json"], `"productName": "Inkuna"`, `"productName": "Other"`, 1)
		}, "false"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repository := t.TempDir()
			files := map[string]string{}
			for file, contents := range versionFiles {
				files[file] = contents
			}
			write := func() {
				for file, contents := range files {
					path := filepath.Join(repository, filepath.FromSlash(file))
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			git(t, repository, "init", "-q")
			write()
			git(t, repository, "add", "-A")
			git(t, repository, "commit", "-q", "-m", "base")
			git(t, repository, "tag", "base")
			test.change(files)
			write()
			git(t, repository, "add", "-A")
			git(t, repository, "commit", "-q", "-m", "change")
			command := exec.Command("bash", script, "base")
			command.Dir = repository
			output, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("the version check failed: %v\n%s", err, output)
			}
			if got := strings.TrimSpace(string(output)); got != test.want {
				t.Fatalf("the version check said %s, want %s", got, test.want)
			}
		})
	}
}
