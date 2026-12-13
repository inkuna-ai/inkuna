// Package version reports which source a build of the app or inkunactl came
// from. The build stamps it with -ldflags -X (Taskfile.yml's LDFLAGS), so both
// binaries read the same two variables and `inkunactl update` can tell whether
// an install is behind. A build that skipped the stamps, such as `go install`
// or a plain `go build`, falls back to what Go records in the binary's build
// info.
package version

import (
	"runtime/debug"
	"strings"
)

// Dev is what a build reports for its version or its commit when neither the
// stamps nor Go's build info say, as in `go run` or a test binary.
const Dev = "dev"

// shortCommit is how many characters of the commit a version made from the
// commit alone keeps: git describe --always's default abbreviation.
const shortCommit = 7

// version and commit are set at link time:
//
//	-X github.com/inkuna-ai/inkuna/internal/version.version=$(git describe --tags --always --dirty)
//	-X github.com/inkuna-ai/inkuna/internal/version.commit=$(git rev-parse HEAD)
//
// They are variables rather than constants because -X can only set a string
// variable, and unexported so nothing else in the program can change them.
var (
	version string
	commit  string
)

// Info is the version and commit a build was made from.
type Info struct {
	// Version is `git describe --tags --always --dirty` at build time: the
	// nearest tag, or the short commit until the repository has tags, with
	// "-dirty" when the checkout had uncommitted changes. An unstamped build
	// reports its Go module version instead, such as v0.2.1 or a
	// pseudo-version, still with "-dirty" when the checkout had changes.
	Version string `json:"version"`
	// Commit is the full commit the build was made from.
	Commit string `json:"commit"`
}

// Current is this build's version and commit. Each comes from the stamps,
// then from Go's build info, and is Dev when neither has it.
func Current() Info {
	build, _ := debug.ReadBuildInfo()
	return info(version, commit, build)
}

// info takes the build info as an argument, rather than reading it, so tests
// can give it each kind of build. build is nil when the binary has none.
func info(version, commit string, build *debug.BuildInfo) Info {
	var module, revision string
	var modified bool
	if build != nil {
		// A build outside a module, such as `go run file.go`, reports
		// "(devel)", which says nothing about the source.
		if build.Main.Version != "(devel)" {
			module = build.Main.Version
		}
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
	}
	if version == "" {
		version = buildVersion(module, revision, modified)
	}
	if commit == "" {
		commit = revision
	}
	if version == "" {
		version = Dev
	}
	if commit == "" {
		commit = Dev
	}
	return Info{Version: version, Commit: commit}
}

// buildVersion is the version Go's build info gives a build: the module
// version, or the short commit when the build has only VCS information. Go
// marks a module version built from a modified checkout with "+dirty"; it
// becomes "-dirty" here, as it does for any build whose vcs.modified is set, the suffix `git describe --dirty` uses, because
// `inkunactl update` reads that suffix to tell such a build from its commit.
func buildVersion(module, revision string, modified bool) string {
	if module != "" {
		base, dirty := strings.CutSuffix(module, "+dirty")
		if dirty || modified {
			return base + "-dirty"
		}
		return base
	}
	if revision == "" {
		return ""
	}
	short := revision[:min(len(revision), shortCommit)]
	if modified {
		return short + "-dirty"
	}
	return short
}

// String is the version and commit on one line, for a health check or a log.
func (info Info) String() string {
	return info.Version + " (commit " + info.Commit + ")"
}
