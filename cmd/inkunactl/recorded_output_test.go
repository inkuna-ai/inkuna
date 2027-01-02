package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// recordedRules runs one stage at a time, so a run's events come in one
// order.
const recordedRules = `version: 1
default:
  stages:
    - id: implement
      title: Implement
      kind: agent
      agent: implementer
      permission: worktree-write
    - id: approval
      kind: approval
      review: true
      dependsOn: [implement]
`

// recordings are the outputs in testdata/cli: what the commands really
// print against the offline fixture, with what differs between runs
// replaced. TestWorkflowContractGoldenFixtures records hand-written values
// instead, so it cannot see a command that fills the envelope differently.
type recordings struct {
	mu   sync.Mutex
	used []string
}

// recordedStatuses are all the statuses an envelope can have.
var recordedStatuses = []workflowStatus{statusOK, statusPaused, statusNeedsInput, statusCancelled, statusTimedOut, statusInvalid, statusFailed}

// check compares output with the recording name, where places are the paths
// the test put things at.
func (recorded *recordings) check(t *testing.T, name, output string, places map[string]string) {
	t.Helper()
	recorded.mu.Lock()
	recorded.used = append(recorded.used, name)
	recorded.mu.Unlock()
	assertGolden(t, filepath.Join("testdata", "cli", name), []byte(steady(output, places)))
}

var (
	changingID     = regexp.MustCompile(`\b[a-z]+(?:-[a-z]+)*-[0-9]{15,}\b`)
	changingHash   = regexp.MustCompile(`\b(?:[0-9a-f]{64}|[0-9a-f]{40}|[0-9a-f]{32})\b`)
	changingTime   = regexp.MustCompile(`\b[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?Z`)
	changingLength = regexp.MustCompile(`("(?:[A-Za-z]+Ms|duration_ms)": ?)[0-9]+`)
	changingModel  = regexp.MustCompile(`"gpt-[^"]+"`)
	changingTable  = regexp.MustCompile(`("(?:pricingVersion|routingPolicyVersion|inkunaVersion)": )"?[^",\n]+"?`)
	changingPerson = regexp.MustCompile(`("approver": )"[^"]*"`)
	placeInText    = regexp.MustCompile(`<(?:repository|data)>[^"\s]*`)
	planDocument   = regexp.MustCompile(`(?ms)^    "document": \{.*?^    \}`)
	hashNamesByLen = map[int]string{64: "sha256", 40: "commit", 32: "id"}
)

// steady replaces what differs between two runs of the same commands: IDs
// and hashes, numbered as they first appear so that two of the same still
// match, times, lengths of time, paths, who ran it, and what routing and prices chose,
// which change without the output's shape changing. A plan's document has versions and recorded keys
// of its own (pkg/engine/testdata/documents), and holds the built-in agents'
// prompts, so only its presence is kept.
func steady(output string, places map[string]string) string {
	output = strings.ReplaceAll(output, "\r\n", "\n")
	for place, path := range places {
		forms := []string{path}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			// The longer form first: on macOS one ends with the other.
			forms = []string{resolved, path}
		}
		for _, form := range forms {
			quoted, _ := json.Marshal(form)
			for _, written := range []string{strings.Trim(string(quoted), `"`), form, filepath.ToSlash(form)} {
				output = strings.ReplaceAll(output, written, "<"+place+">")
			}
		}
	}
	output = placeInText.ReplaceAllStringFunc(output, func(path string) string {
		return strings.ReplaceAll(strings.ReplaceAll(path, `\\`, "/"), `\`, "/")
	})
	output = planDocument.ReplaceAllString(output, `    "document": "<plan document>"`)
	numbered := func(pattern *regexp.Regexp, kind func(string) string) {
		names, count := map[string]string{}, map[string]int{}
		output = pattern.ReplaceAllStringFunc(output, func(value string) string {
			if names[value] == "" {
				count[kind(value)]++
				names[value] = fmt.Sprintf("<%s-%d>", kind(value), count[kind(value)])
			}
			return names[value]
		})
	}
	numbered(changingID, func(id string) string { return id[:strings.LastIndex(id, "-")] })
	numbered(changingHash, func(hash string) string { return hashNamesByLen[len(hash)] })
	output = changingLength.ReplaceAllString(output, `$1"<ms>"`)
	output = changingModel.ReplaceAllString(output, `"<model>"`)
	output = changingTable.ReplaceAllString(output, `$1"<version>"`)
	output = changingPerson.ReplaceAllString(output, `$1"<user>"`)
	return changingTime.ReplaceAllString(output, "<time>")
}

// recordedScript is a script of commands on its own fixture, each recorded.
type recordedScript struct {
	cli
	recorded *recordings
}

func newRecordedScript(t *testing.T, recorded *recordings) recordedScript {
	t.Helper()
	offline := stopped(t, fixture.Options{Rules: recordedRules})
	offline.Runtime.On("implement", fakeruntime.Reply{Files: map[string]string{"flag.go": "package flag\n"}, Acted: true, Delay: time.Minute})
	return recordedScript{cli: cli{offline: offline}, recorded: recorded}
}

// expect runs a command with --json, checks its exit code, and compares its
// envelope with the recording name.
func (script recordedScript) expect(t *testing.T, name string, code int, args ...string) testEnvelope {
	t.Helper()
	outcome := within(t, func() workflowOutcome { return script.run(append(args, "--json")...) })
	if outcome.code != code {
		t.Fatalf("%v exited %d, want %d\n%s%s", args, outcome.code, code, outcome.stdout, outcome.stderr)
	}
	script.compare(t, name, outcome.stdout)
	return outcome.envelope(t)
}

func (script recordedScript) compare(t *testing.T, name, output string) {
	t.Helper()
	script.recorded.check(t, name, output, map[string]string{"repository": script.offline.Repository, "data": script.offline.DataDir})
}

func (script recordedScript) plan(t *testing.T) []string {
	t.Helper()
	plan := planned(t, script.offline)
	return []string{"--plan", string(plan.ID), "--digest", plan.Digest}
}

// refusing is a policy that refuses to start runs.
type refusing struct{}

func (refusing) Name() string { return "require-tests" }

func (policy refusing) Register(registrar extension.Registrar) error {
	registrar.Policy(policy)
	return nil
}

func (refusing) Check(_ context.Context, decision extension.Decision) (extension.Verdict, error) {
	if decision.Point != extension.PointRunStart {
		return extension.Verdict{}, nil
	}
	return extension.Verdict{Refuse: true, Reason: "the plan has no tests"}, nil
}

// recordedScripts are the commands recorded, one script to a test.
var recordedScripts = map[string]func(*testing.T, *recordings){
	"from plan to finish": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		var plan pkgengine.Plan
		script.expect(t, "plan.json", exitOK, "plan", "--project", script.offline.ProjectID, "--title", "Add a flag", "Add a --verbose flag").result(t, &plan)
		var approval pkgengine.Approval
		script.expect(t, "approve-plan.json", exitOK, "approve", "--plan", string(plan.ID), "--digest", plan.Digest).result(t, &approval)
		paused := script.expect(t, "run-paused-at-review.json", exitPaused, "run", "--approval", string(approval.ID))
		var run pkgengine.Run
		paused.result(t, &run)
		review := paused.Pending[0]
		script.expect(t, "status-run.json", exitOK, "status", string(run.ID))
		script.expect(t, "status-page.json", exitOK, "status")
		script.expect(t, "decisions.json", exitOK, "decisions", "--run", string(run.ID))
		script.expect(t, "approve-review.json", exitOK, "approve", "--run", string(run.ID), "--decision", string(review.ID), "--stage", review.Stage, "--round", "1", "--approve")
		script.expect(t, "events.json", exitOK, "events", string(run.ID))
		script.compare(t, "events.jsonl", script.run("events", "--jsonl", string(run.ID)).stdout)
		script.expect(t, "resume-completed.json", exitInvalid, "resume", "--round", "1", string(run.ID))
	},
	"changes requested": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		review, run := pausedByScript(t, script.cli, script.offline)
		script.expect(t, "approve-request-changes.json", exitPaused, "approve", "--run", string(run.ID), "--decision", string(review.ID), "--stage", review.Stage, "--round", "1", "--request-changes", "Name the flag --debug")
	},
	"cancelled and resumed": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		_, run := pausedByScript(t, script.cli, script.offline)
		script.expect(t, "cancel.json", exitOK, "cancel", string(run.ID))
		script.expect(t, "resume-paused.json", exitPaused, "resume", "--round", "1", string(run.ID))
	},
	"planned only": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		script.expect(t, "run-dry-run.json", exitOK, "run", "--dry-run", "--project", script.offline.ProjectID, "Add a flag")
		script.expect(t, "run-paused-at-plan.json", exitPaused, "run", "--project", script.offline.ProjectID, "Add a flag")
	},
	"streamed": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		outcome := script.run(append([]string{"run", "--jsonl"}, script.plan(t)...)...)
		if outcome.code != exitPaused {
			t.Fatalf("run --jsonl exited %d\n%s", outcome.code, outcome.stderr)
		}
		script.compare(t, "run.jsonl", outcome.stdout)
	},
	"an unanswered question": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		asksADatabase(script.offline)
		script.expect(t, "run-needs-input.json", exitNeedsInput, append([]string{"run"}, script.plan(t)...)...)
	},
	"a signal": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		args := script.plan(t)
		script.offline.Runtime.On("implement", fakeruntime.Reply{Block: true})
		relay := make(chan os.Signal, 1)
		script.signals = func() (<-chan os.Signal, func()) { return relay, func() {} }
		go func() {
			waitForCall(t, script.offline, "implement")
			relay <- os.Interrupt
		}()
		script.expect(t, "run-cancelled.json", exitCancelled, append([]string{"run"}, args...)...)
	},
	"a time limit": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		args := script.plan(t)
		script.offline.Runtime.On("implement", fakeruntime.Reply{Block: true})
		limit := newLimits()
		script.after = limit.after
		go func() {
			waitForCall(t, script.offline, "implement")
			limit.timeout <- time.Time{}
		}()
		script.expect(t, "run-timed-out.json", exitTimedOut, limit.args(append([]string{"run"}, args...)...)...)
	},
	"a failed stage": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		script.offline.Runtime.On("implement", fakeruntime.Reply{Err: errors.New("the agent crashed"), Delay: time.Minute})
		script.expect(t, "run-failed.json", exitFailed, append([]string{"run"}, script.plan(t)...)...)
	},
	"a policy's refusal": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		args := script.plan(t)
		script.extensions = []extension.Extension{refusing{}}
		script.expect(t, "run-refused.json", exitInvalid, append([]string{"run"}, args...)...)
	},
	"beside the app": func(t *testing.T, recorded *recordings) {
		script := recordedScript{cli: cli{offline: fixture.New(t, fixture.Options{Rules: recordedRules})}, recorded: recorded}
		script.expect(t, "plan-beside-the-app.json", exitFailed, "plan", "--project", script.offline.ProjectID, "Add a flag")
		script.expect(t, "status-not-found.json", exitInvalid, "status", "run-missing")
	},
	"a workflow file": func(t *testing.T, recorded *recordings) {
		script := newRecordedScript(t, recorded)
		file := filepath.Join(script.offline.DataDir, "workflow.json")
		if err := os.WriteFile(file, []byte(`{"version":1,"id":"workflow","taskId":"task","defaultRuntime":"codex","maxConcurrency":1,"createdAt":"2027-01-01T00:00:00Z","steps":[{"id":"check","title":"Check","kind":"evaluation","permission":"read-only","commands":[["git","--version"]],"budget":{"wallTimeSeconds":60}}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, args := range map[string][]string{"validate.json": {"validate", "--json", file}, "validate-usage.json": {"validate", "--json"}} {
			outcome := script.run(args...)
			outcome.envelope(t)
			script.compare(t, name, outcome.stdout)
		}
	},
}

// What each command prints is what was recorded, every command and every
// status has a recording, and every recording is of something. A change
// that fails this is a change to what scripts read: see Compatibility in
// docs/cli.md before recording it with -update-contract-golden.
func TestEveryCommandsOutputIsRecorded(t *testing.T) {
	t.Parallel()
	recorded := &recordings{}
	var mu sync.Mutex
	ran := 0
	t.Run("scripts", func(t *testing.T) {
		for name, script := range recordedScripts {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				script(t, recorded)
				mu.Lock()
				defer mu.Unlock()
				ran++
			})
		}
	})
	if ran != len(recordedScripts) {
		return // -run chose some of them, or one failed.
	}
	entries, err := os.ReadDir(filepath.Join("testdata", "cli"))
	if err != nil {
		t.Fatal(err)
	}
	commands, statuses := map[string]bool{}, map[workflowStatus]bool{}
	for _, entry := range entries {
		if !slices.Contains(recorded.used, entry.Name()) {
			t.Errorf("no script records testdata/cli/%s: remove it", entry.Name())
		}
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join("testdata", "cli", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var envelope testEnvelope
		if err := json.Unmarshal(data, &envelope); err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		statuses[envelope.Status] = true
		if envelope.Status == statusOK || envelope.Status == statusPaused {
			commands[envelope.Command] = true
		}
	}
	for _, subcommand := range (workflowCommand{}).subcommands() {
		if !commands["workflow "+subcommand.name] {
			t.Errorf("workflow %s has no recorded result: add it to recordedScripts", subcommand.name)
		}
	}
	for _, status := range recordedStatuses {
		if !statuses[status] {
			t.Errorf("no recording has status %s", status)
		}
	}
}

// The other documents scripts read. They find the data directory through
// the environment, so this runs alone.
func TestTheOtherJSONOutputIsRecorded(t *testing.T) {
	recorded := &recordings{}
	record := func(name, output string) {
		t.Helper()
		assertGolden(t, filepath.Join("testdata", "other", name), []byte(steady(output, nil)))
		recorded.used = append(recorded.used, name)
	}
	_, installation := sinksFixture(t)
	for _, step := range []struct {
		name string
		args []string
	}{
		{"sinks.json", []string{"--json"}},
		{"sinks-dead.json", []string{"dead", "--json", "example/audit"}},
		{"sinks-redeliver.json", []string{"redeliver", "--json", "example/audit", installation + "/audit/1"}},
		{"sinks-forget.json", []string{"forget", "--json", "example/old"}},
		{"sinks-not-found.json", []string{"dead", "--json", "example/nothing"}},
	} {
		output, _, _ := sinks(t, step.args...)
		record(step.name, output)
	}

	var output bytes.Buffer
	if err := run([]string{"version", "--json"}, nil, &output); err != nil {
		t.Fatal(err)
	}
	record("version.json", regexp.MustCompile(`": "[^"]*"`).ReplaceAllString(output.String(), `": "<text>"`))

	script := newRecordedScript(t, recorded)
	_, paused := pausedByScript(t, script.cli, script.offline)
	t.Setenv("INKUNA_DATA_DIR", script.offline.DataDir)
	t.Setenv("INKUNA_CONFIG", filepath.Join(script.offline.DataDir, "inkuna.yaml"))
	output.Reset()
	if err := run([]string{"run", "manifest", string(paused.ID)}, nil, &output); err != nil {
		t.Fatal(err)
	}
	record("run-manifest.json", output.String())
}
