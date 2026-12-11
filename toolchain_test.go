package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/inkuna-ai/inkuna/internal/prereq"
)

// The toolchain CI builds with is pinned in the file each tool's own setup
// reads, and docs/building.md lists every pin in one table, so a result can
// be repeated on the toolchain that produced it. These tests fail when the
// workflows, the pinned files, and the table drift apart.

// workflowJob is the part of a GitHub Actions job these tests read.
type workflowJob struct {
	RunsOn   string `yaml:"runs-on"`
	Strategy struct {
		Matrix struct {
			// OS is ci.yml's expression that picks the images by event.
			OS      string `yaml:"os"`
			Include []struct {
				OS string `yaml:"os"`
			} `yaml:"include"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []struct {
		Uses string            `yaml:"uses"`
		With map[string]string `yaml:"with"`
	} `yaml:"steps"`
}

func workflows(t *testing.T) map[string]map[string]workflowJob {
	t.Helper()
	paths, err := filepath.Glob(".github/workflows/*.yml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find the workflows: %v", err)
	}
	result := map[string]map[string]workflowJob{}
	for _, path := range paths {
		var workflow struct {
			Jobs map[string]workflowJob `yaml:"jobs"`
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(data, &workflow); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		result[filepath.Base(path)] = workflow.Jobs
	}
	return result
}

// runners is every image a job can run on: its runs-on, or each image its
// matrix names when runs-on is the matrix's.
func (job workflowJob) runners() []string {
	if !strings.Contains(job.RunsOn, "matrix.os") {
		return []string{job.RunsOn}
	}
	var labels []string
	for _, entry := range job.Strategy.Matrix.Include {
		labels = append(labels, entry.OS)
	}
	for _, quoted := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(job.Strategy.Matrix.OS, -1) {
		labels = append(labels, quoted[1])
	}
	// ci.yml's expression names an image once per event it runs on.
	slices.Sort(labels)
	return slices.Compact(labels)
}

// pinnedGo is the toolchain line of go.mod without its "go" prefix.
func pinnedGo(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^toolchain go(\S+)`).FindSubmatch(data)
	if match == nil {
		t.Fatal("go.mod has no toolchain line, so CI's Go is not pinned")
	}
	return string(match[1])
}

func pinnedNode(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(".node-version")
	if err != nil {
		t.Fatal(err)
	}
	version := strings.TrimSpace(string(data))
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version) {
		t.Fatalf(".node-version is %q, not an exact version", version)
	}
	return version
}

// buildingRow is the row of a table in docs/building.md whose first cell is
// first, or "" when there is none.
func buildingRow(t *testing.T, first string) string {
	t.Helper()
	data, err := os.ReadFile("docs/building.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "| "+first+" |") {
			return line
		}
	}
	return ""
}

func TestEveryWorkflowSetsUpThePinnedToolchain(t *testing.T) {
	var taskVersions []string
	for file, jobs := range workflows(t) {
		for name, job := range jobs {
			for _, step := range job.Steps {
				action, _, _ := strings.Cut(step.Uses, "@")
				switch action {
				case "actions/setup-go":
					if step.With["go-version-file"] != "go.mod" || step.With["go-version"] != "" {
						t.Errorf("%s %s: setup-go must read go-version-file: go.mod, not %v", file, name, step.With)
					}
				case "actions/setup-node":
					if step.With["node-version-file"] != ".node-version" || step.With["node-version"] != "" {
						t.Errorf("%s %s: setup-node must read node-version-file: .node-version, not %v", file, name, step.With)
					}
				case "go-task/setup-task":
					taskVersions = append(taskVersions, step.With["version"])
				}
			}
		}
	}
	if len(taskVersions) == 0 {
		t.Fatal("no workflow sets up Task")
	}
	for _, version := range taskVersions {
		if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version) || version != taskVersions[0] {
			t.Errorf("every workflow must set up the same exact Task, got %v", taskVersions)
			break
		}
	}
	if taskVersions[0] != prereq.TaskCI {
		t.Errorf("the workflows set up Task %s, but prereq.TaskCI says %s", taskVersions[0], prereq.TaskCI)
	}
	if row := buildingRow(t, "Task"); !strings.Contains(row, "`"+taskVersions[0]+"`") {
		t.Errorf("docs/building.md's Task row must name `%s`, has %q", taskVersions[0], row)
	}
}

func TestEveryRunnerImageIsPinnedAndListed(t *testing.T) {
	for file, jobs := range workflows(t) {
		for name, job := range jobs {
			for _, label := range job.runners() {
				if label == "" || strings.HasSuffix(label, "-latest") {
					t.Errorf("%s %s: runs on %q; name an image by its version, so it changes only with a commit", file, name, label)
					continue
				}
				if buildingRow(t, "`"+label+"`") == "" {
					t.Errorf("%s %s: runs on %s, which docs/building.md's runner table does not list", file, name, label)
				}
			}
		}
	}
}

func TestThePinnedGoAndNodeAreListedAndMeetTheMinimums(t *testing.T) {
	goVersion, nodeVersion := pinnedGo(t), pinnedNode(t)
	// The pins are what CI uses; a local build needs only the minimums the
	// install wizard checks, which the pins must satisfy.
	if !strings.HasPrefix(goVersion, prereq.GoMinimum+".") {
		t.Errorf("toolchain go%s is not a %s release, the Go go.mod's go line asks for", goVersion, prereq.GoMinimum)
	}
	if !strings.HasPrefix(nodeVersion, prereq.NodeMinimum+".") {
		t.Errorf(".node-version %s is not a Node.js %s release, the minimum the install wizard checks", nodeVersion, prereq.NodeMinimum)
	}
	// Doctor and the install wizard show these beside what is installed.
	if prereq.GoCI != goVersion || prereq.NodeCI != nodeVersion {
		t.Errorf("prereq.GoCI %s and NodeCI %s must be the pins, go%s and %s", prereq.GoCI, prereq.NodeCI, goVersion, nodeVersion)
	}
	if row := buildingRow(t, "Go"); !strings.Contains(row, "`"+goVersion+"`") {
		t.Errorf("docs/building.md's Go row must name `%s`, has %q", goVersion, row)
	}
	if row := buildingRow(t, "Node.js"); !strings.Contains(row, "`"+nodeVersion+"`") {
		t.Errorf("docs/building.md's Node.js row must name `%s`, has %q", nodeVersion, row)
	}

	var frontend struct {
		Engines map[string]string `json:"engines"`
	}
	data, err := os.ReadFile("frontend/package.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &frontend); err != nil {
		t.Fatal(err)
	}
	if want := ">=" + prereq.NodeMinimum; frontend.Engines["node"] != want {
		t.Errorf("frontend/package.json engines.node = %q, want %q", frontend.Engines["node"], want)
	}
}

// task baseline measures on CI's Go, which it names in GOTOOLCHAIN because
// a newer installed Go would otherwise run it.
func TestTheBaselineIsMeasuredOnThePinnedGo(t *testing.T) {
	data, err := os.ReadFile("Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	var taskfile struct {
		Tasks map[string]struct {
			Env map[string]string `yaml:"env"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(data, &taskfile); err != nil {
		t.Fatal(err)
	}
	if got, want := taskfile.Tasks["baseline"].Env["GOTOOLCHAIN"], "go"+pinnedGo(t); got != want {
		t.Errorf("task baseline sets GOTOOLCHAIN=%q, want %q, go.mod's toolchain line", got, want)
	}
}

// A runner the table lists but no workflow uses is a pin nobody checks.
func TestTheRunnerTableListsOnlyRunnersInUse(t *testing.T) {
	var used []string
	for _, jobs := range workflows(t) {
		for _, job := range jobs {
			used = append(used, job.runners()...)
		}
	}
	data, err := os.ReadFile("docs/building.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile("(?m)^\\| `((?:ubuntu|macos|windows)-[^`]+)` \\|").FindAllStringSubmatch(string(data), -1) {
		if !slices.Contains(used, match[1]) {
			t.Errorf("docs/building.md lists runner %s, which no workflow uses", match[1])
		}
	}
}
