package orchestrator_test

// Fixtures for the Jev staffing spike (#25, docs/jev.md). Each is the
// staffing request the planner builds for one task, planned from this
// repository's own .inkuna directory, with a hand label for every agent
// stage. The live eval (jev_eval_test.go) asks Jev and the LLM orchestrator
// about the same requests and measures both against the labels.
//
// INKUNA_JEV_FIXTURES=write go test ./internal/orchestrator -run TestJevWriteFixtures
// replans every task and rewrites each fixture's request, keeping its labels.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/planner"
	"github.com/inkuna-ai/inkuna/internal/repository"
	"github.com/inkuna-ai/inkuna/internal/rules"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/skill"
)

const jevFixtureDir = "testdata/jev"

// jevFixture is one task's staffing request and its labels.
type jevFixture struct {
	Name string `json:"name"`
	// Covers says what the fixture is in the set for.
	Covers  string               `json:"covers"`
	Rule    string               `json:"rule"`
	Request orchestrator.Request `json:"request"`
	// Labels holds the expected assignment of every agent stage, by stage id.
	Labels map[string]jevLabel `json:"labels"`
}

// jevLabel is the assignment a stage should get. Skills is the stage's whole
// set after validation: its required skills and the extras it should get.
type jevLabel struct {
	Agent  string   `json:"agent"`
	Score  int      `json:"score"`
	Skills []string `json:"skills"`
	Why    string   `json:"why"`
}

func loadJevFixtures(t *testing.T) []jevFixture {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(jevFixtureDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixtures := make([]jevFixture, 0, len(paths))
	for _, path := range paths {
		if filepath.Base(path) == jevLLMRecordFile {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture jevFixture
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&fixture); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		fixtures = append(fixtures, fixture)
	}
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].Name < fixtures[j].Name })
	return fixtures
}

// registry rebuilds the agents the request offered. A remote agent in a
// request is always one marked for automatic staffing: the planner offers no
// other. A stage a rule staffed may name an agent the request does not
// offer, such as a remote agent that is not marked, and Validate only checks
// that the decision keeps it.
func (fixture jevFixture) registry() agent.Registry {
	definitions := make([]agent.Definition, 0, len(fixture.Request.Agents))
	for _, brief := range fixture.Request.Agents {
		definition := agent.Definition{
			Name: brief.Name, Description: brief.Description, Permission: brief.Permission, Runtime: brief.Runtime,
			TaskKinds: brief.Kinds, Skills: brief.Skills, Tags: brief.Tags, Source: agent.SourceBuiltIn,
		}
		if brief.Runtime == domain.RuntimeRemote {
			definition.Runtime, definition.Source, definition.Auto = "", agent.SourceRemote, true
		}
		definitions = append(definitions, definition)
	}
	return agent.NewRegistry(definitions)
}

func (fixture jevFixture) available() map[string]bool {
	available := make(map[string]bool, len(fixture.Request.Skills))
	for _, brief := range fixture.Request.Skills {
		available[brief.ID] = true
	}
	return available
}

func (fixture jevFixture) task() domain.TaskSpec {
	brief := fixture.Request.Task
	return domain.TaskSpec{Kind: brief.Kind, Title: brief.Title, Objective: brief.Objective, AcceptanceCriteria: brief.AcceptanceCriteria, Constraints: brief.Constraints, Labels: brief.Labels}
}

// labelled is the labels as a decision, so Validate checks them as it checks
// any orchestrator's.
func (fixture jevFixture) labelled() orchestrator.Decision {
	decision := orchestrator.Decision{}
	for _, stage := range fixture.Request.Stages {
		label := fixture.Labels[stage.ID]
		decision.Assignments = append(decision.Assignments, orchestrator.Assignment{
			StageID: stage.ID, Agent: label.Agent, Skills: label.Skills,
			Complexity: domain.ComplexityAssessment{Score: label.Score, Rationale: label.Why}, Rationale: label.Why,
		})
	}
	return decision
}

// eligible is the agents Go would accept for a stage, in the request's
// order: a writable stage needs a writable agent. A stage the rule staffed
// has only its own.
func (fixture jevFixture) eligible(stage orchestrator.StageBrief) []orchestrator.AgentBrief {
	if stage.Agent != "" {
		return nil
	}
	eligible := make([]orchestrator.AgentBrief, 0, len(fixture.Request.Agents))
	for _, candidate := range fixture.Request.Agents {
		if stage.Permission == domain.PermissionWorktree && candidate.Permission != domain.PermissionWorktree {
			continue
		}
		eligible = append(eligible, candidate)
	}
	return eligible
}

// TestJevFixtures runs in task ci, without a key: every fixture's labels are
// a decision Go accepts, and together the fixtures cover what #25 asks for.
func TestJevFixtures(t *testing.T) {
	fixtures := loadJevFixtures(t)
	if len(fixtures) < 20 {
		t.Fatalf("want about 20 fixtures, found %d", len(fixtures))
	}
	kinds := map[domain.TaskKind]bool{}
	var readOnlyAuto, writableAuto, remoteOffered, remoteNamed, choices int
	for _, fixture := range fixtures {
		kinds[fixture.Request.Task.Kind] = true
		for _, stage := range fixture.Request.Stages {
			if _, ok := fixture.Labels[stage.ID]; !ok {
				t.Errorf("%s: stage %q has no label", fixture.Name, stage.ID)
			}
			switch {
			case stage.Agent != "" && stage.Runtime == domain.RuntimeRemote:
				remoteNamed++
			case stage.Agent == "" && stage.Permission == domain.PermissionWorktree:
				writableAuto++
			case stage.Agent == "":
				readOnlyAuto++
			}
			if len(fixture.eligible(stage)) > 1 {
				choices++
			}
		}
		for id := range fixture.Labels {
			if !slices.ContainsFunc(fixture.Request.Stages, func(stage orchestrator.StageBrief) bool { return stage.ID == id }) {
				t.Errorf("%s: label for unknown stage %q", fixture.Name, id)
			}
		}
		if slices.ContainsFunc(fixture.Request.Agents, func(brief orchestrator.AgentBrief) bool { return brief.Runtime == domain.RuntimeRemote }) {
			remoteOffered++
		}
		labelled := fixture.labelled()
		validated, err := orchestrator.Validate(labelled, fixture.Request.Stages, fixture.registry(), fixture.available())
		if err != nil {
			t.Errorf("%s: labels are not a valid decision: %v", fixture.Name, err)
			continue
		}
		// Validate adds a stage's required skills and sorts; a label that
		// already says the whole set comes back unchanged.
		for index, assignment := range validated.Assignments {
			if want := sorted(labelled.Assignments[index].Skills); !slices.Equal(assignment.Skills, want) {
				t.Errorf("%s: stage %q label skills %v, but the stage's whole set is %v", fixture.Name, assignment.StageID, want, assignment.Skills)
			}
		}
	}
	for _, kind := range []domain.TaskKind{domain.TaskResearch, domain.TaskBugfix, domain.TaskImplementation, domain.TaskReview, domain.TaskDocumentation, domain.TaskSkillAuthoring} {
		if !kinds[kind] {
			t.Errorf("no fixture for task kind %s", kind)
		}
	}
	if readOnlyAuto == 0 || writableAuto == 0 {
		t.Errorf("want read-only and writable auto stages, have %d and %d", readOnlyAuto, writableAuto)
	}
	if remoteOffered == 0 || remoteNamed == 0 {
		t.Errorf("want a remote agent offered for automatic staffing and one only a rule names, have %d and %d", remoteOffered, remoteNamed)
	}
	if choices < 10 {
		t.Errorf("want at least 10 stages with a real choice of agent, have %d", choices)
	}
}

func sorted(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// jevTask is one task the generator plans.
type jevTask struct {
	name, covers string
	// rule is the rule the task must match; a task that matches another,
	// say through a keyword, is a mistake in the table.
	rule  string
	task  domain.TaskSpec
	rules string
}

// The remote advisors of every fixture's machine: one the orchestrator may
// pick, and one only a rule may use.
var jevRemotes = []agent.Definition{
	{Name: "threat-modeler", Description: "A security team's external advisor that threat-models a proposed design or change: the assets, the attackers, the paths between them, and the mitigations. It sees only what the stage sends it, not the repository.", TaskKinds: []domain.TaskKind{domain.TaskResearch, domain.TaskReview}, Tags: []string{"security", "external"}, Auto: true},
	{Name: "license-auditor", Description: "A legal team's external advisor that checks dependencies' licenses against the project's license and lists any that conflict.", TaskKinds: []domain.TaskKind{domain.TaskResearch}, Tags: []string{"legal", "external"}},
}

// jevLicenseRules has a stage only a rule may give the license auditor, with
// an auto stage after it.
const jevLicenseRules = `version: 1
rules:
  - name: license-review
    description: New dependencies get a license audit from the legal team's advisor, then a summary.
    when:
      kind: [research]
      keywords: [license]
    then:
      stages:
        - id: audit
          title: Audit the new dependencies' licenses
          kind: agent
          agent: license-auditor
          permission: read-only
        - id: summarize
          title: Summarize what the audit means for the release
          kind: agent
          agent: auto
          permission: read-only
          skills: [conventions]
          dependsOn: [audit]
        - id: approval
          kind: approval
          dependsOn: [summarize]
`

func task(kind domain.TaskKind, title, objective string, criteria ...string) domain.TaskSpec {
	return domain.TaskSpec{
		Version: 1, ID: "task", Kind: kind, Title: title, Objective: objective, AcceptanceCriteria: criteria,
		Repository: ".", Priority: 1, Source: domain.TaskSource{Kind: "request"}, Budget: domain.Budget{WallTimeSeconds: 1800},
	}
}

var jevTasks = []jevTask{
	{name: "impl-settings-toggle", covers: "a view change with its Go binding: the UI specialist, not the first implementation agent", rule: "default",
		task: task(domain.TaskImplementation, "Notify when a run waits for approval", "Add a Settings switch that turns on a desktop notification when a run reaches an approval gate, stored in inkuna.yaml.", "The switch is in Settings and saved in inkuna.yaml", "A notification shows when a run waits for approval and the switch is on")},
	{name: "impl-run-view-filter", covers: "a view-only change", rule: "default",
		task: task(domain.TaskImplementation, "Filter the run view's steps by status", "Let the run view show only the steps that failed, are running, or wait for input, from a filter above the step list.", "The filter lists each status with its count")},
	{name: "impl-cli-json", covers: "a narrow CLI change that follows a pattern: low score", rule: "default",
		task: task(domain.TaskImplementation, "Add --json to inkunactl branch list", "Give `inkunactl branch list` a --json flag that prints the branches as JSON, as `inkunactl doctor` does.")},
	{name: "impl-routing-overrides", covers: "configuration and planning across packages", rule: "default",
		task: task(domain.TaskImplementation, "Per-repository routing bands", "Let a repository entry in inkuna.yaml override routing bands for its own runs, validated like the global bands, and show which bands a plan used.", "Strict decoding rejects unknown keys", "The plan shows the bands it used", "docs/configuration.md documents the key", "Existing configurations keep working")},
	{name: "impl-rules-tests", covers: "a tests-only task: the test writer", rule: "default",
		task: task(domain.TaskImplementation, "Table tests for rule parsing errors", "Add table-driven tests that pin every error message rules.Parse returns for a malformed rules file. Change no production code.", "Every error path in rules.Parse has a case")},
	{name: "impl-usage-index", covers: "a storage change without the schema rule's keywords: the migration writer by judgment", rule: "default",
		task: task(domain.TaskImplementation, "Speed up the usage view", "The usage view takes seconds on a large history because usage records are scanned by task. Add an index on usage records by task id and the storage query that uses it.", "The usage query uses the index")},
	{name: "impl-artifact-streaming", covers: "a cross-cutting change: high score", rule: "default",
		task: task(domain.TaskImplementation, "Stream partial artifacts to the run view", "Publish a worker's partial artifacts on the A2A bus as it writes them, store them in the artifact store, and show them in the run view as they arrive, without changing the handoff contract.", "Partial artifacts appear before the step finishes", "The final artifact replaces the partial ones", "A worker that never streams behaves as before", "Concurrent steps do not mix their artifacts")},
	{name: "sec-mcp-secrets", covers: "the security rule: an auto stage beside a named reviewer", rule: "security",
		task: task(domain.TaskImplementation, "Keep undeclared secrets from MCP servers", "An MCP server process inherits every secret the worker has. Give each server only the secrets inkuna.yaml declares for it.", "A server gets only its declared secrets", "No secret reaches the model or an artifact")},
	{name: "sec-symlink-escape", covers: "a security bugfix: high score", rule: "security",
		task: task(domain.TaskBugfix, "Worker writes outside the worktree through a symlink", "A worker can write outside its worktree by declaring an output path through a symlink it created, which escapes the sandbox. Refuse such paths.", "A symlinked output path that leaves the worktree is refused", "Outputs inside the worktree still work")},
	{name: "schema-retry-count", covers: "the schema rule: both stages named, scores only", rule: "schema-change",
		task: task(domain.TaskImplementation, "Store each step's retry count", "Add a retry count to each step in SQLite and show it on the step's row in the run view.", "Older databases migrate forward")},
	{name: "bug-diff-scroll", covers: "a view bug: the UI specialist fixes it", rule: "bugfix",
		task: task(domain.TaskBugfix, "Diff view jumps to the top on a new commit", "When a step commits while the diff view is open, the view scrolls back to the top and loses the reader's place.", "The scroll position holds when a commit arrives")},
	{name: "bug-staffing-reuse", covers: "a planning bug with an unknown cause", rule: "bugfix",
		task: task(domain.TaskBugfix, "Replanning reuses another rule's staffing", "After replanning a task under another rule, the plan shows a staffing decision made for the first rule, with stages that no longer exist.", "A replan under another rule asks again or reuses only an identical call")},
	{name: "bug-cache-cost", covers: "a narrow arithmetic bug", rule: "bugfix",
		task: task(domain.TaskBugfix, "Cost per task counts cached tokens at the full rate", "The cost shown for a task prices cache-read tokens as fresh input tokens, so a long task looks several times more expensive than it was.", "Cache reads are priced at the cache-read rate")},
	{name: "research-feedback-rounds", covers: "read-only research: the researcher", rule: "read-only",
		task: task(domain.TaskResearch, "How a feedback round picks stages to rerun", "Trace how a feedback round decides which stages run again and in what order, and say where that logic lives.")},
	{name: "research-remote-threats", covers: "threat modeling: the remote advisor marked auto", rule: "read-only",
		task: task(domain.TaskResearch, "Threat-model remote advisors' artifacts", "Threat-model accepting artifacts from remote A2A advisors into later workers' prompts: who could abuse it, how, and what mitigations Inkuna needs.", "Lists attack paths with their mitigations")},
	{name: "research-license", covers: "a remote agent only a rule may use, beside an auto stage", rule: "license-review", rules: jevLicenseRules,
		task: task(domain.TaskResearch, "License check for the new Markdown dependencies", "Check the licenses of the Markdown packages added this release against Inkuna's FSL license and say whether the release can ship.")},
	{name: "review-branch-cleanup", covers: "an ordinary diff review: the reviewer", rule: "read-only",
		task: task(domain.TaskReview, "Review the branch cleanup change", "Review the change that prunes finished runs' worktrees when a new run starts, for correctness and convention.")},
	{name: "review-secret-handling", covers: "a security review: the security reviewer over the first reviewer", rule: "read-only",
		task: task(domain.TaskReview, "Review how the TypeSafe key is handled", "Review the Jev client's handling of the TypeSafe API key for leaks into errors, logs, prompts, or worker environments.", "Every path the key takes is checked")},
	{name: "review-storage-refactor", covers: "a large review: a higher score", rule: "read-only",
		task: task(domain.TaskReview, "Review the storage layer refactor", "Review a refactor that splits internal/storage into a package per table across about thirty files, looking for behaviour changes.")},
	{name: "docs-routing-bands", covers: "documentation: the named documenter, score only", rule: "docs",
		task: task(domain.TaskDocumentation, "Document routing policy v2", "Describe routing policy v2's bands in docs/configuration.md: what each score gets on each runtime and how to override it.")},
	{name: "skill-perf-agent", covers: "skill authoring: one candidate, no choice to make", rule: "inkuna-directory",
		task: task(domain.TaskSkillAuthoring, "Add a Go profiling agent", "Add a repository agent that profiles Go hot paths with pprof and reports what to change, with a skill describing how Inkuna's benchmarks run.")},
}

// capture records the staffing request and declines, so planning falls back
// and nothing is called.
type capture struct{ request *orchestrator.Request }

func (remote capture) Decide(_ context.Context, request orchestrator.Request, _ orchestrator.Options, _ agentruntime.EventSink) (orchestrator.Decision, orchestrator.Call, error) {
	*remote.request = request
	return orchestrator.Decision{}, orchestrator.Call{}, errors.New("captured")
}

func TestJevWriteFixtures(t *testing.T) {
	if os.Getenv("INKUNA_JEV_FIXTURES") != "write" {
		t.Skip("set INKUNA_JEV_FIXTURES=write to replan the Jev fixtures")
	}
	const root = "../.."
	document, _, err := rules.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	local, err := agent.Build(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, skipped := local.WithRemote(jevRemotes)
	if len(skipped) > 0 {
		t.Fatalf("remote agents skipped: %v", skipped)
	}
	packages, err := skill.Discover(filepath.Join(root, ".inkuna", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	profile, err := repository.Inspect(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(jevFixtureDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range jevTasks {
		taskRules := document
		if entry.rules != "" {
			if taskRules, err = rules.Parse(entry.rules); err != nil {
				t.Fatalf("%s: %v", entry.name, err)
			}
		}
		var request orchestrator.Request
		result, err := planner.Build(context.Background(), planner.Input{
			Task: entry.task, Repository: profile, Skills: packages, Rules: taskRules, Registry: registry,
			DefaultRuntime: domain.RuntimeClaude, Orchestrator: capture{&request},
		})
		if err != nil {
			t.Fatalf("%s: %v", entry.name, err)
		}
		if result.RuleName != entry.rule {
			t.Fatalf("%s planned under rule %q, want %q", entry.name, result.RuleName, entry.rule)
		}
		if len(request.Stages) == 0 {
			t.Fatalf("%s: the planner asked the orchestrator nothing", entry.name)
		}
		path := filepath.Join(jevFixtureDir, entry.name+".json")
		fixture := jevFixture{Labels: map[string]jevLabel{}}
		if data, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
		}
		fixture.Name, fixture.Covers, fixture.Rule, fixture.Request = entry.name, entry.covers, result.RuleName, request
		for _, stage := range request.Stages {
			if _, ok := fixture.Labels[stage.ID]; !ok {
				fixture.Labels[stage.ID] = jevLabel{Agent: stage.Agent, Skills: stage.Skills}
			}
		}
		data, err := json.MarshalIndent(fixture, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%-26s %-16s %s\n", entry.name, result.RuleName, stagesSummary(fixture))
	}
}

func stagesSummary(fixture jevFixture) string {
	parts := make([]string, 0, len(fixture.Request.Stages))
	for _, stage := range fixture.Request.Stages {
		who := stage.Agent
		if who == "" {
			names := make([]string, 0)
			for _, candidate := range fixture.eligible(stage) {
				names = append(names, candidate.Name)
			}
			who = "auto{" + strings.Join(names, ",") + "}"
		}
		parts = append(parts, fmt.Sprintf("%s[%s %s]", stage.ID, stage.Permission, who))
	}
	return strings.Join(parts, " ")
}
