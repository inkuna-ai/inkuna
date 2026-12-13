// Command pathcheck fails when a binary contains a path from the machine
// that built it: the checkout, the home directory, GOROOT, the module cache,
// or GOPATH.
//
// Go records the absolute path of every source file it compiles, for stack
// traces and debuggers, unless it builds with -trimpath. A release built
// without it would carry the CI runner's directories, and two builds of the
// same commit in different directories would differ. Taskfile.yml builds
// with -trimpath; task ci and release.yml run this on what they build, so a
// build that drops the flag fails rather than ships.
//
//	go run ./cmd/pathcheck bin/inkunactl build/bin/Inkuna
//
// Run it from the checkout the binaries were built in.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: pathcheck binary...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	roots, err := buildRoots()
	if err != nil {
		fmt.Fprintln(os.Stderr, "pathcheck:", err)
		os.Exit(1)
	}
	failed := false
	for _, name := range flag.Args() {
		data, err := os.ReadFile(name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pathcheck:", err)
			os.Exit(1)
		}
		for _, found := range findRoots(data, roots) {
			failed = true
			fmt.Fprintf(os.Stderr, "pathcheck: %s contains the %s %s %d times, such as %q\n", name, found.Root.Name, found.Root.Path, found.Count, found.Example)
		}
	}
	if failed {
		fmt.Fprintln(os.Stderr, "pathcheck: build with go build -trimpath, or wails build -trimpath, as Taskfile.yml does")
		os.Exit(1)
	}
}

// root is a directory on the build machine that must not appear in a
// binary.
type root struct {
	// Name says what the directory is, for the message.
	Name string
	Path string
}

// buildRoots is this machine's directories a build could record: the
// working directory, which is the checkout, the home directory, and the Go
// toolchain's own.
func buildRoots() ([]root, error) {
	checkout, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("find the checkout: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("find the home directory: %w", err)
	}
	output, err := exec.Command("go", "env", "-json", "GOROOT", "GOMODCACHE", "GOPATH").Output()
	if err != nil {
		return nil, fmt.Errorf("read go env: %w", err)
	}
	var env struct{ GOROOT, GOMODCACHE, GOPATH string }
	if err := json.Unmarshal(output, &env); err != nil {
		return nil, fmt.Errorf("read go env: %w", err)
	}
	roots := []root{
		{"checkout", checkout},
		{"home directory", home},
		{"GOROOT", env.GOROOT},
		{"module cache", env.GOMODCACHE},
	}
	for _, path := range filepath.SplitList(env.GOPATH) {
		roots = append(roots, root{"GOPATH", path})
	}
	return roots, nil
}

// found is a root a binary contains.
type found struct {
	Root  root
	Count int
	// Example is the first string the root appears in, so the message says
	// what recorded it: a source file, a module, a C object.
	Example string
}

// minRoot is the shortest path searched for. A shorter one, such as a home
// directory of "/", would match text that is no path at all.
const minRoot = 4

// findRoots says which roots data contains, in the order given.
func findRoots(data []byte, roots []root) []found {
	var result []found
	for _, root := range roots {
		count, first := 0, -1
		for _, spelling := range spellings(root.Path) {
			for index := 0; ; {
				at := bytes.Index(data[index:], []byte(spelling))
				if at < 0 {
					break
				}
				if first < 0 || index+at < first {
					first = index + at
				}
				count++
				index += at + len(spelling)
			}
		}
		if count > 0 {
			result = append(result, found{Root: root, Count: count, Example: surrounding(data, first)})
		}
	}
	return result
}

// spellings is every way a binary could record path: as given, with its
// symbolic links resolved (macOS's /var is /private/var), and with either
// separator, since Go records forward slashes on Windows and C compilers
// backslashes.
func spellings(path string) []string {
	if len(path) < minRoot {
		return nil
	}
	paths := []string{path}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		paths = append(paths, resolved)
	}
	var result []string
	for _, path := range paths {
		path = strings.TrimRight(path, `/\`)
		if len(path) < minRoot {
			continue
		}
		forward := strings.ReplaceAll(path, `\`, "/")
		result = append(result, forward, strings.ReplaceAll(forward, "/", `\`))
	}
	slices.Sort(result)
	return slices.Compact(result)
}

// surrounding is the run of printable bytes around data[at], at most 200
// bytes long.
func surrounding(data []byte, at int) string {
	const most = 100
	printable := func(b byte) bool { return b >= 0x20 && b < 0x7f }
	start := at
	for start > 0 && at-start < most && printable(data[start-1]) {
		start--
	}
	end := at
	for end < len(data) && end-at < most && printable(data[end]) {
		end++
	}
	return string(data[start:end])
}
