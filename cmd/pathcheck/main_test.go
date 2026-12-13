package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestFindRoots(t *testing.T) {
	roots := []root{
		{"checkout", "/home/runner/work/inkuna/inkuna"},
		{"home directory", "/home/runner"},
		{"GOROOT", `C:\hostedtoolcache\windows\go\1.27.5\x64`},
	}
	data := []byte("\x00\x01/home/runner/work/inkuna/inkuna/internal/app/service.go\x00" +
		"C:/hostedtoolcache/windows/go/1.27.5/x64/src/runtime/proc.go\x00" +
		"github.com/inkuna-ai/inkuna/internal/app/service.go\x00")
	got := findRoots(data, roots)
	want := []found{
		{roots[0], 1, "/home/runner/work/inkuna/inkuna/internal/app/service.go"},
		{roots[1], 1, "/home/runner/work/inkuna/inkuna/internal/app/service.go"},
		{roots[2], 1, "C:/hostedtoolcache/windows/go/1.27.5/x64/src/runtime/proc.go"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findRoots() = %+v, want %+v", got, want)
	}
	// What -trimpath records instead: module paths, and go/src for the
	// standard library.
	trimmed := []byte("github.com/inkuna-ai/inkuna/internal/app/service.go\x00runtime/proc.go\x00")
	if got := findRoots(trimmed, roots); len(got) != 0 {
		t.Fatalf("findRoots() of a trimmed binary = %+v, want none", got)
	}
}

func TestFindRootsCountsEveryOccurrence(t *testing.T) {
	roots := []root{{"module cache", "/go/pkg/mod"}}
	data := []byte("/go/pkg/mod/a.go\x00/go/pkg/mod/b.go\x00\\go\\pkg\\mod\\c.c\x00")
	got := findRoots(data, roots)
	if len(got) != 1 || got[0].Count != 3 || got[0].Example != "/go/pkg/mod/a.go" {
		t.Fatalf("findRoots() = %+v, want 3 occurrences, the first /go/pkg/mod/a.go", got)
	}
}

// A home directory of "/" or "C:\" would match any path at all.
func TestSpellingsSkipsShortRoots(t *testing.T) {
	for _, path := range []string{"", "/", `C:\`, "/a"} {
		if got := spellings(path); len(got) != 0 {
			t.Errorf("spellings(%q) = %q, want none", path, got)
		}
	}
	if got, want := spellings(`C:\Users\runneradmin\`), []string{"C:/Users/runneradmin", `C:\Users\runneradmin`}; !slices.Equal(got, want) {
		t.Errorf("spellings() = %q, want %q", got, want)
	}
}

func TestSurroundingStopsAtUnprintableBytes(t *testing.T) {
	data := []byte("\x00ab/home/x/y.go\x01cd")
	if got := surrounding(data, 3); got != "ab/home/x/y.go" {
		t.Fatalf("surrounding() = %q", got)
	}
}

// Builds a small program in a directory of its own, as this checkout's
// binaries are built: without -trimpath the binary holds the directory and
// GOROOT, and with it, neither.
func TestTrimpathRemovesTheBuildMachinesPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":  "module example.com/hello\n\ngo 1.26\n",
		"main.go": "package main\n\nfunc main() { panic(\"hello\") }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	roots, err := buildRoots()
	if err != nil {
		t.Fatal(err)
	}
	build := func(flags ...string) []found {
		t.Helper()
		binary := filepath.Join(dir, "hello")
		command := exec.Command("go", append(append([]string{"build"}, flags...), "-o", binary, ".")...)
		command.Env = append(os.Environ(), "GOFLAGS=", "CGO_ENABLED=0")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go build %v: %v\n%s", flags, err, output)
		}
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		return findRoots(data, roots)
	}
	untrimmed := build()
	names := make([]string, 0, len(untrimmed))
	for _, found := range untrimmed {
		names = append(names, found.Root.Name)
	}
	if !slices.Contains(names, "checkout") || !slices.Contains(names, "GOROOT") {
		t.Fatalf("a build without -trimpath contains %v, want the checkout and GOROOT among them", names)
	}
	if trimmed := build("-trimpath"); len(trimmed) != 0 {
		t.Fatalf("a build with -trimpath contains %+v, want none", trimmed)
	}
}
