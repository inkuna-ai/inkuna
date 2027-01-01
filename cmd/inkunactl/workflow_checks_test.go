package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/testutil/fixture"
	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
)

// checkedRules send a change through a verify stage that names no commands
// and a review gate.
const checkedRules = `version: 1
default:
  stages:
    - id: write
      kind: agent
      agent: implementer
      permission: worktree-write
    - id: verify
      kind: evaluation
      dependsOn: [write]
    - id: approval
      kind: approval
      review: true
      dependsOn: [verify]
`

// A repository no check is found for says so in its plan, at its review
// gate, and in its run, each in the JSON and in words.
func TestAStageThatChecksNothingSaysSo(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{Rules: checkedRules})
	plan := planned(t, offline)
	if words := describePlan(plan); !strings.Contains(words, "checks nothing: no command was found") {
		t.Errorf("the plan does not say nothing is checked:\n%s", words)
	}
	outcome := cli{offline: offline}.run("run", "--json", "--plan", string(plan.ID), "--digest", plan.Digest)
	var run pkgengine.Run
	outcome.envelope(t).result(t, &run)
	if outcome.code != exitPaused || !reflect.DeepEqual(run.NothingChecked, []string{"verify"}) {
		t.Fatalf("run = %d %q, nothing checked by %v", outcome.code, outcome.stderr, run.NothingChecked)
	}
	if !strings.Contains(outcome.stderr, "nothing was checked: no command was found for stage verify") {
		t.Errorf("the review gate does not say nothing was checked: %q", outcome.stderr)
	}
	if words := describeRun(run); !strings.Contains(words, "nothing checked by stage verify") {
		t.Errorf("the run does not say nothing was checked:\n%s", words)
	}
}

// The commands found for a repository are in its plan before anything runs.
func TestAPlanListsTheCommandsItsChecksRun(t *testing.T) {
	t.Parallel()
	offline := stopped(t, fixture.Options{Rules: checkedRules, Files: map[string]string{"go.mod": "module sample\n"}})
	plan := planned(t, offline)
	var commands [][]string
	for _, stage := range plan.Stages {
		if stage.ID == "verify" {
			commands = stage.Commands
		}
	}
	if !reflect.DeepEqual(commands, [][]string{{"go", "test", "./..."}}) {
		t.Errorf("verify runs %v", commands)
	}
	if words := describePlan(plan); !strings.Contains(words, "runs go test ./...") || strings.Contains(words, "checks nothing") {
		t.Errorf("the plan does not list its check:\n%s", words)
	}
}

func TestACommandLineKeepsItsArgumentsApart(t *testing.T) {
	t.Parallel()
	if got := commandLine([]string{"go", "test", "-run", "Test A", ""}); got != `go test -run "Test A" ""` {
		t.Errorf("command line = %s", got)
	}
}
