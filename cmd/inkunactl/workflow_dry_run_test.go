package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

// keptByADryRun are the tables a dry run may add to: what its planning calls
// spent, and the staffing decision the same request can reuse.
var keptByADryRun = map[string]bool{"usage": true, "staffing_decisions": true}

// rowsOf counts the rows of every table of the data directory's database.
func rowsOf(t *testing.T, dataDir string) map[string]int {
	t.Helper()
	store, err := storage.OpenReadOnly(filepath.Join(dataDir, "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	names, err := store.DB().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = names.Close() }()
	var tables []string
	for names.Next() {
		var name string
		if err := names.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := names.Err(); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, table := range tables {
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+table+`"`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		counts[table] = count
	}
	return counts
}

// repositoryState is the repository's branches, worktrees, and uncommitted
// files.
func repositoryState(t *testing.T, repository string) string {
	t.Helper()
	var state strings.Builder
	for _, args := range [][]string{{"for-each-ref"}, {"worktree", "list", "--porcelain"}, {"status", "--porcelain", "--ignored"}} {
		command := exec.Command("git", args...)
		command.Dir = repository
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		state.Write(output)
	}
	return state.String()
}

// settledBranching is a repository's whole branching configuration. Without
// one, approving a plan writes the proposed settings, which changes the
// configuration its run starts under.
const settledBranching = `version: 1
tracker: none
branch:
  base: main
  pattern: "{type}/{slug}"
  types: [feature, bug, chore, refactor, hotfix, enabler]
  maxLength: 50
worktrees:
  enabled: true
  location: ../{repo}-worktrees
  cleanup: listener
out:
  cleanup: archive
`

// A dry run prints the plan and leaves nothing of it: no row in any table
// but what planning spent and decided, and nothing in the repository. The
// plan and the run made next, under the same configuration, carry its hash.
func TestADryRunPlansAndChangesNothing(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{Orchestrated: true, Files: map[string]string{".inkuna/branching.yaml": settledBranching}})
	rows, repository := rowsOf(t, offline.DataDir), repositoryState(t, offline.Repository)
	outcome := cli{offline: offline}.run("run", "--dry-run", "--json", "--project", offline.ProjectID, "--title", "Add a flag", "Add a flag")
	var dry pkgengine.DryRun
	outcome.envelope(t).result(t, &dry)
	if outcome.code != exitOK || len(dry.Stages) == 0 || len(dry.ConfigurationHash) != 64 || len(dry.Document) == 0 || dry.Title != "Add a flag" {
		t.Fatalf("dry run = %d %q: %+v", outcome.code, outcome.stderr, dry)
	}
	after := rowsOf(t, offline.DataDir)
	for table, count := range after {
		if count != rows[table] && !keptByADryRun[table] {
			t.Errorf("the dry run took %s from %d rows to %d", table, rows[table], count)
		}
	}
	if after["usage"] <= rows["usage"] {
		t.Error("what the dry run's planning spent was not recorded")
	}
	if now := repositoryState(t, offline.Repository); now != repository {
		t.Errorf("the dry run changed the repository:\n%s\nwas:\n%s", now, repository)
	}

	var plan pkgengine.Plan
	cli{offline: offline}.run("plan", "--json", "--project", offline.ProjectID, "--title", "Add a flag", "Add a flag").envelope(t).result(t, &plan)
	if plan.ConfigurationHash != dry.ConfigurationHash {
		t.Fatalf("the plan's configuration is %q, the dry run's %q", plan.ConfigurationHash, dry.ConfigurationHash)
	}
	started := cli{offline: offline}.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
	var run pkgengine.Run
	started.envelope(t).result(t, &run)
	if run.ConfigurationHash != dry.ConfigurationHash {
		t.Fatalf("the run's configuration is %q, the dry run's %q", run.ConfigurationHash, dry.ConfigurationHash)
	}
	if want := "run " + string(run.ID) + " started, round 1 (configuration " + run.ConfigurationHash + ")"; !strings.Contains(started.stderr, want) {
		t.Fatalf("stderr does not say %q: %q", want, started.stderr)
	}
}

// For a person, the plan is on stdout and says nothing came of it.
func TestADryRunIsReadable(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	outcome := cli{offline: offline}.run("run", "--dry-run", "--project", offline.ProjectID, "Add a flag")
	if outcome.code != exitOK || !strings.Contains(outcome.stdout, "nothing was saved or started") || !strings.Contains(outcome.stdout, "configuration: ") || !strings.Contains(outcome.stdout, "security") {
		t.Fatalf("dry run = %d %q %q", outcome.code, outcome.stdout, outcome.stderr)
	}
}

// A flag about a run or a stored plan is refused with --dry-run rather than
// ignored.
func TestADryRunRefusesWhatItWouldIgnore(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--plan", "p", "--digest", "d"}, {"--approval", "a"}, {"--from", "r", "--round", "1"}, {"--start-over", "A task"},
		{"--no-wait", "A task"}, {"--answers", "f", "A task"}, {"--wait-timeout", "1m", "A task"}, {"--operation-id", "k", "A task"},
		{"--jsonl", "A task"}, {}, {"--timeout", "0", "A task"},
	} {
		if outcome := runWorkflowIn(t.TempDir(), append([]string{"run", "--dry-run"}, args...)...); outcome.code != exitInvalid {
			t.Errorf("run --dry-run %v = %d %q, want it refused", args, outcome.code, outcome.stderr)
		}
	}
}

// A resumed run and a rerun's plan carry the configuration as it is then,
// not as it was when the run first started.
func TestAResumedRunCarriesTheConfigurationItResumesUnder(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{})
	plan := planned(t, offline)
	offline.Runtime.On("security", fakeruntime.Reply{Err: context.DeadlineExceeded}, fakeruntime.Reply{})
	var first pkgengine.Run
	cli{offline: offline}.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest).envelope(t).result(t, &first)
	if first.State != pkgengine.RunFailed || first.ConfigurationHash == "" {
		t.Fatalf("the first run = %+v", first)
	}
	writeSkill(t, offline.Repository)
	var rerun pkgengine.Plan
	cli{offline: offline}.run("plan", "--json", "--from", string(first.ID)).envelope(t).result(t, &rerun)
	resumed := cli{offline: offline}.run("resume", "--json", "--round", "1", string(first.ID))
	var second pkgengine.Run
	resumed.envelope(t).result(t, &second)
	if second.ConfigurationHash == "" || second.ConfigurationHash == first.ConfigurationHash || rerun.ConfigurationHash != second.ConfigurationHash {
		t.Fatalf("the configuration was %q, the rerun's plan has %q, and the resumed run %q", first.ConfigurationHash, rerun.ConfigurationHash, second.ConfigurationHash)
	}
	if !strings.Contains(resumed.stderr, "started, round 2 (configuration "+second.ConfigurationHash+")") {
		t.Fatalf("stderr does not announce the round: %q", resumed.stderr)
	}
}

// writeSkill adds a skill to the repository, which changes its
// configuration.
func writeSkill(t *testing.T, repository string) {
	t.Helper()
	directory := filepath.Join(repository, ".inkuna", "skills", "style")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte("---\nname: style\ndescription: Style\n---\nWrite well.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}
