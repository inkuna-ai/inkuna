package app

import (
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/repository"
)

// manifestReadLimit is how much of a manifest is read to choose a check.
const manifestReadLimit = 1 << 20

// makeTestTarget is a rule in a Makefile with test among its targets, and
// not an assignment to a variable of that name.
var makeTestTarget = regexp.MustCompile(`(?m)^(?:[^\s#:=][^#:=\n]*[ \t])?test(?:[ \t]+[^#:=\n]*)?[ \t]*::?(?:[^=:]|$)`)

// verificationCommands are the checks of a verify stage that names none,
// from what the repository holds (docs/rules.md#detected-checks). A command
// that would fail whatever the agent did is worse than none, so each is
// chosen only when the repository says it has tests of that kind. None
// means nothing is checked, which the plan and the run both say.
func verificationCommands(profile repository.Profile) [][]string {
	// A Taskfile is the repository's own word on how it is tested.
	if directories := manifestDirectories(profile.Manifests, "Taskfile.yml"); len(directories) > 0 {
		commands := make([][]string, 0, len(directories))
		for _, directory := range directories {
			commands = append(commands, inDirectory(directory, []string{"task"}, "--dir", "test"))
		}
		return commands
	}
	var commands [][]string
	for _, directory := range manifestDirectories(profile.Manifests, "go.mod") {
		commands = append(commands, inDirectory(directory, []string{"go"}, "-C", "test", "./..."))
	}
	for _, directory := range manifestDirectories(profile.Manifests, "package.json") {
		if hasNPMTest(readManifest(profile, directory, "package.json")) {
			commands = append(commands, inDirectory(directory, []string{"npm"}, "--prefix", "test"))
		}
	}
	// pytest finds the tests below where it runs, so a project inside one
	// that has a command needs none. One inside a project that only
	// configures a tool does.
	pythonChecks := map[string][]string{}
	var python []string
	for _, directory := range manifestDirectories(profile.Manifests, "pyproject.toml") {
		if command := pythonCheck(profile, directory); command != nil {
			pythonChecks[directory] = command
			python = append(python, directory)
		}
	}
	for _, directory := range outermost(python) {
		commands = append(commands, pythonChecks[directory])
	}
	for _, directory := range testedCrates(profile) {
		command := []string{"cargo", "test", "--workspace"}
		if directory != "." {
			command = append(command, "--manifest-path", path.Join(directory, "Cargo.toml"))
		}
		commands = append(commands, command)
	}
	if len(commands) > 0 {
		return commands
	}
	// A Makefile beside any of those usually wraps the same tests, so it is
	// asked only when nothing else is known.
	var tested []string
	for _, directory := range manifestDirectories(profile.Manifests, "Makefile") {
		if makeTestTarget.Match(readManifest(profile, directory, "Makefile")) {
			tested = append(tested, directory)
		}
	}
	for _, directory := range outermost(tested) {
		commands = append(commands, inDirectory(directory, []string{"make"}, "-C", "test"))
	}
	return commands
}

// inDirectory is a program's command, told to work in directory with flag
// unless that is the repository's root.
func inDirectory(directory string, program []string, flag string, arguments ...string) []string {
	command := append([]string(nil), program...)
	if directory != "." {
		command = append(command, flag, directory)
	}
	return append(command, arguments...)
}

// hasNPMTest reports whether a package.json has a test script of its own:
// not none, which npm refuses to run, and not the one npm init writes,
// which always fails.
func hasNPMTest(manifest []byte) bool {
	var parsed struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(manifest, &parsed) != nil {
		return false
	}
	script := strings.TrimSpace(parsed.Scripts["test"])
	return script != "" && !strings.Contains(script, "no test specified")
}

// pythonCheck runs pytest the way the project manages its environment, and
// is nil for a project that does not say it uses pytest.
func pythonCheck(profile repository.Profile, directory string) []string {
	usesPytest := strings.Contains(string(readManifest(profile, directory, "pyproject.toml")), "pytest")
	for _, name := range []string{"pytest.ini", "conftest.py", "tests/conftest.py"} {
		usesPytest = usesPytest || hasFile(profile, directory, name)
	}
	switch {
	case !usesPytest:
		return nil
	case hasFile(profile, directory, "uv.lock"):
		return inDirectory(directory, []string{"uv"}, "--directory", "run", "pytest")
	case hasFile(profile, directory, "poetry.lock"):
		return inDirectory(directory, []string{"poetry"}, "--directory", "run", "pytest")
	}
	python := "python3"
	if runtime.GOOS == "windows" {
		python = "python"
	}
	command := []string{python, "-m", "pytest"}
	if directory != "." {
		command = append(command, directory)
	}
	return command
}

// testedCrates are the directories cargo test runs in so that every crate
// it can test is tested once: each workspace, and each crate no workspace
// above it covers.
func testedCrates(profile repository.Profile) []string {
	directories := manifestDirectories(profile.Manifests, "Cargo.toml")
	workspaces := map[string]cargoWorkspace{}
	for _, directory := range directories {
		if workspace, ok := readCargoWorkspace(readManifest(profile, directory, "Cargo.toml")); ok {
			workspaces[directory] = workspace
		}
	}
	var tested []string
	for _, directory := range directories {
		_, covered := workspaces[directory]
		covered = !covered && slices.ContainsFunc(directories, func(above string) bool {
			workspace, ok := workspaces[above]
			// A crate inside a workspace that neither lists nor excludes it
			// counts as covered: cargo refuses to work in one.
			inside, below := insideOf(directory, above)
			return ok && below && !workspace.leavesOut(inside)
		})
		if !covered && !isFixture(directory) {
			tested = append(tested, directory)
		}
	}
	return tested
}

// isFixture reports whether a crate lies in a folder of test data, where it
// is often meant not to build.
func isFixture(directory string) bool {
	return slices.ContainsFunc(strings.Split(directory, "/"), func(name string) bool {
		return name == "tests" || name == "testdata" || name == "fixtures"
	})
}

// cargoWorkspace is what a Cargo.toml's [workspace] table says of the crates
// inside it.
type cargoWorkspace struct{ members, exclude []string }

// leavesOut reports whether the workspace excludes the crate at a path
// inside it. As in cargo, a path that members names too is not excluded.
func (workspace cargoWorkspace) leavesOut(crate string) bool {
	under := func(listed string) bool {
		listed = path.Clean(listed)
		_, below := insideOf(crate, listed)
		return crate == listed || below
	}
	return slices.ContainsFunc(workspace.exclude, under) && !slices.ContainsFunc(workspace.members, under)
}

var (
	tomlComment    = regexp.MustCompile(`(?m)^((?:[^"'#\n]|"[^"\n]*"|'[^'\n]*')*)#.*$`)
	cargoTable     = regexp.MustCompile(`(?m)^[ \t]*\[[ \t]*workspace[ \t]*\][ \t]*\r?$`)
	tomlNextTable  = regexp.MustCompile(`(?m)^[ \t]*\[[^\],"']+\]{1,2}[ \t]*\r?$`)
	cargoPathsList = regexp.MustCompile(`(?m)^[ \t]*(members|exclude)[ \t]*=[ \t]*\[([^\]]*)\]`)
	tomlString     = regexp.MustCompile(`"([^"\n]*)"|'([^'\n]*)'`)
)

// readCargoWorkspace reads the two lists of a Cargo.toml's [workspace] table,
// and reports whether it has one. It reads only how those are written in
// practice, not all of TOML: a list it misses leaves a crate out of the
// plan, where the person can add it.
func readCargoWorkspace(manifest []byte) (cargoWorkspace, bool) {
	text := tomlComment.ReplaceAllString(string(manifest), "$1")
	start := cargoTable.FindStringIndex(text)
	if start == nil {
		// [workspace.package] and the like make a workspace too.
		return cargoWorkspace{}, strings.Contains(text, "[workspace.")
	}
	table := text[start[1]:]
	if end := tomlNextTable.FindStringIndex(table); end != nil {
		table = table[:end[0]]
	}
	var workspace cargoWorkspace
	for _, list := range cargoPathsList.FindAllStringSubmatch(table, -1) {
		var paths []string
		for _, quoted := range tomlString.FindAllStringSubmatch(list[2], -1) {
			paths = append(paths, quoted[1]+quoted[2])
		}
		if list[1] == "members" {
			workspace.members = paths
		} else {
			workspace.exclude = paths
		}
	}
	return workspace, true
}

// insideOf is a directory's path from one above it, and whether it is below
// that one at all. Both are relative to the repository's root.
func insideOf(directory, above string) (string, bool) {
	if above == "." {
		return directory, directory != "."
	}
	return strings.CutPrefix(directory, above+"/")
}

func hasFile(profile repository.Profile, directory, name string) bool {
	info, err := os.Stat(filepath.Join(profile.Root, filepath.FromSlash(directory), filepath.FromSlash(name)))
	return err == nil && info.Mode().IsRegular()
}

// readManifest is a manifest's content, or nil when it cannot be read: no
// check is then chosen from it.
func readManifest(profile repository.Profile, directory, name string) []byte {
	if !hasFile(profile, directory, name) {
		return nil
	}
	file, err := os.Open(filepath.Join(profile.Root, filepath.FromSlash(directory), name))
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, manifestReadLimit))
	if err != nil {
		return nil
	}
	return data
}

// outermost leaves out each directory inside another of the list.
func outermost(directories []string) []string {
	var kept []string
	for _, directory := range directories {
		inside := false
		for _, other := range directories {
			_, below := insideOf(directory, other)
			inside = inside || below
		}
		if !inside {
			kept = append(kept, directory)
		}
	}
	return kept
}

// manifestDirectories are the directories holding a manifest of this name,
// relative to the repository's root and sorted.
func manifestDirectories(manifests []string, name string) []string {
	directories := make(map[string]bool)
	for _, manifest := range manifests {
		clean := filepath.Clean(filepath.FromSlash(manifest))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.Base(clean) != name {
			continue
		}
		directories[filepath.ToSlash(filepath.Dir(clean))] = true
	}
	result := make([]string, 0, len(directories))
	for directory := range directories {
		result = append(result, directory)
	}
	sort.Strings(result)
	return result
}
