package version

import (
	"encoding/json"
	"runtime/debug"
	"testing"
)

// Current reads this binary's own build info. A test binary has neither
// stamps nor VCS information, so what it reports depends only on how Go
// built it; info's tests below cover each kind of build.
func TestCurrentReadsTheBuildInfo(t *testing.T) {
	build, _ := debug.ReadBuildInfo()
	if got, want := Current(), info("", "", build); got != want {
		t.Fatalf("Current() = %+v, want %+v", got, want)
	}
}

func TestInfo(t *testing.T) {
	const revision = "e212b11056aef66e0cb92fc5fefe110542a5a7ba"
	vcs := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: revision},
			{Key: "vcs.time", Value: "2026-12-12T13:33:25Z"},
			{Key: "vcs.modified", Value: modified},
		}
	}
	module := func(version string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: "github.com/inkuna-ai/inkuna", Version: version}, Settings: settings}
	}
	tests := []struct {
		name            string
		version, commit string
		build           *debug.BuildInfo
		want            Info
	}{
		{
			name:    "stamped by task build",
			version: "v1.2.0-3-gabc1234-dirty", commit: "abc1234def",
			build: module("v0.2.2-0.20261212133325-e212b11056ae", vcs("false")...),
			want:  Info{Version: "v1.2.0-3-gabc1234-dirty", Commit: "abc1234def"},
		},
		{
			name:  "go install at a release, from the module proxy",
			build: module("v0.2.1"),
			want:  Info{Version: "v0.2.1", Commit: Dev},
		},
		{
			name:  "go build in a clean checkout",
			build: module("v0.2.2-0.20261212133325-e212b11056ae", vcs("false")...),
			want:  Info{Version: "v0.2.2-0.20261212133325-e212b11056ae", Commit: revision},
		},
		{
			name:  "go build in a checkout with changes",
			build: module("v0.2.2-0.20261212133325-e212b11056ae+dirty", vcs("true")...),
			want:  Info{Version: "v0.2.2-0.20261212133325-e212b11056ae-dirty", Commit: revision},
		},
		{
			name:  "only VCS information",
			build: module("(devel)", vcs("false")...),
			want:  Info{Version: "e212b11", Commit: revision},
		},
		{
			name:  "only VCS information, with changes",
			build: module("", vcs("true")...),
			want:  Info{Version: "e212b11-dirty", Commit: revision},
		},
		{
			name:  "neither",
			build: module("(devel)"),
			want:  Info{Version: Dev, Commit: Dev},
		},
		{
			name: "no build info",
			want: Info{Version: Dev, Commit: Dev},
		},
		{
			name:    "a stamp fills only what it gives",
			version: "v1.2.0",
			build:   module("v0.2.1", vcs("false")...),
			want:    Info{Version: "v1.2.0", Commit: revision},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := info(test.version, test.commit, test.build); got != test.want {
				t.Fatalf("info() = %+v, want %+v", got, test.want)
			}
		})
	}
}

// inkunactl version --json and the update command read this shape.
func TestInfoJSON(t *testing.T) {
	data, err := json.Marshal(info("v1.2.0", "abc1234def", nil))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"version":"v1.2.0","commit":"abc1234def"}`; string(data) != want {
		t.Fatalf("JSON = %s, want %s", data, want)
	}
}

func TestString(t *testing.T) {
	if got, want := info("v1.2.0", "abc1234def", nil).String(), "v1.2.0 (commit abc1234def)"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
