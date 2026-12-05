package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// answering is an Evaluator that returns fixed answers and keeps the request.
type answering struct {
	request typesafe.Request
	answers map[string]typesafe.Answer
}

func (fake *answering) Evaluate(_ context.Context, request typesafe.Request) (typesafe.Response, error) {
	fake.request = request
	return typesafe.Response{Model: "jev-1.14.0", Answers: fake.answers, Usage: typesafe.Usage{InputTokens: 900}}, nil
}

func jevRegistry(t *testing.T) agent.Registry {
	t.Helper()
	registry, shadowed := agent.NewRegistry(agent.BuiltIn()).WithRemote([]agent.Definition{
		{Name: "threat-modeler", Description: "Models threats", Auto: true},
		{Name: "license-auditor", Description: "Audits licenses"},
	})
	if len(shadowed) != 0 {
		t.Fatalf("shadowed %v", shadowed)
	}
	return registry
}

func briefs(registry agent.Registry, names ...string) []AgentBrief {
	out := make([]AgentBrief, 0, len(names))
	for _, name := range names {
		definition, _ := registry.Get(name)
		out = append(out, NewAgentBrief(definition))
	}
	return out
}

func names(agents []AgentBrief) []string {
	out := make([]string, 0, len(agents))
	for _, brief := range agents {
		out = append(out, brief.Name)
	}
	return out
}

func TestJevIsOfferedOnlyAgentsValidateWouldAccept(t *testing.T) {
	registry := jevRegistry(t)
	offered := briefs(registry, agent.Orchestrator, "implementer", "reviewer", "threat-modeler", "license-auditor", "test-writer")
	writable := names(JevCandidates(StageBrief{ID: "build", Permission: domain.PermissionWorktree}, offered, registry))
	if !slices.Equal(writable, []string{"implementer", "test-writer"}) {
		t.Fatalf("a writable stage must get only local writable agents, in the offered order: %v", writable)
	}
	readOnly := names(JevCandidates(StageBrief{ID: "assess", Permission: domain.PermissionReadOnly}, offered, registry))
	if !slices.Equal(readOnly, []string{"implementer", "reviewer", "threat-modeler", "test-writer"}) {
		t.Fatalf("a read-only stage must get every agent but the orchestrator and remote ones not marked auto: %v", readOnly)
	}
	if unknown := JevCandidates(StageBrief{ID: "x", Permission: domain.PermissionReadOnly}, []AgentBrief{{Name: "ghost"}}, registry); len(unknown) != 0 {
		t.Fatalf("an agent the registry does not know is never offered: %v", unknown)
	}
}

func jevTestRequest(registry agent.Registry) Request {
	return Request{
		Task: TaskBrief{Kind: domain.TaskImplementation, Objective: "Add a setting"},
		Stages: []StageBrief{
			{ID: "plan", Title: "Plan", Permission: domain.PermissionReadOnly, Agent: "planner", Skills: []string{"conventions"}},
			{ID: "build", Title: "Build", Permission: domain.PermissionWorktree, DependsOn: []string{"plan"}, Skills: []string{"conventions"}},
			{ID: "check", Title: "Check", Permission: domain.PermissionWorktree, DependsOn: []string{"build"}},
		},
		Agents: briefs(registry, "implementer", "test-writer", "planner"),
		Skills: []SkillBrief{{ID: "conventions", Description: "Rules"}, {ID: "wails-frontend", Description: "React view"}, {ID: "sqlite-migrations", Description: "Schema"}},
	}
}

func TestJevRequestAsksOnlyWhatGoCannotAnswer(t *testing.T) {
	registry := jevRegistry(t)
	request := jevTestRequest(registry)
	request.Agents = briefs(registry, "implementer", "test-writer")
	asked := JevRequest(request, registry, "jev-1.14.0")
	var got []string
	for name := range asked.Questions {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{
		"build/agent", "build/score", "build/skill/sqlite-migrations", "build/skill/wails-frontend",
		"check/agent", "check/score", "check/skill/conventions", "check/skill/sqlite-migrations", "check/skill/wails-frontend",
		"plan/score",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("questions = %v, want %v", got, want)
	}
	state := asked.State.(jevState)
	if len(state.Stages) != 3 || !slices.Equal(state.Stages[1].After, []string{"Plan"}) || state.Stages[0].Agent != "planner" {
		t.Fatalf("state = %+v", state.Stages)
	}
	if _, ok := asked.Questions["build/agent"].(typesafe.Choice); !ok {
		t.Fatal("the agent question is a choice")
	}

	// With one eligible agent, Go answers and no choice is asked.
	request.Agents = briefs(registry, "implementer", "planner")
	if _, asked := JevRequest(request, registry, "jev-1.14.0").Questions["build/agent"]; asked {
		t.Fatal("a stage with one eligible agent needs no agent question")
	}
}

func TestStaffSortsStagesByJevsConfidence(t *testing.T) {
	registry := jevRegistry(t)
	request := jevTestRequest(registry)
	fake := &answering{answers: map[string]typesafe.Answer{
		"plan/score":                    {Type: typesafe.TypeScore, Score: 2.4, Confidence: 0.3},
		"build/agent":                   {Type: typesafe.TypeChoice, Choice: "implementer", Confidence: 0.91, Probabilities: map[string]float64{"implementer": 0.91, "test-writer": 0.09}},
		"build/score":                   {Type: typesafe.TypeScore, Score: 5.6, Confidence: 0.4},
		"build/skill/wails-frontend":    {Type: typesafe.TypeNoul, Noul: 0.95},
		"build/skill/sqlite-migrations": {Type: typesafe.TypeNoul, Noul: 0.69},
		"check/agent":                   {Type: typesafe.TypeChoice, Choice: "test-writer", Confidence: 0.55, Probabilities: map[string]float64{"implementer": 0.45, "test-writer": 0.55}},
		"check/score":                   {Type: typesafe.TypeScore, Score: 3, Confidence: 0.9},
		"check/skill/wails-frontend":    {Type: typesafe.TypeNoul, Noul: 0.1},
		"check/skill/sqlite-migrations": {Type: typesafe.TypeNoul, Noul: 0.1},
	}}
	available := map[string]bool{"conventions": true, "wails-frontend": true, "sqlite-migrations": true}
	staffing, call, err := Jev{Client: fake, MinConfidence: 0.7}.Staff(context.Background(), request, registry, available)
	if err != nil {
		t.Fatal(err)
	}
	if fake.request.Model != typesafe.DefaultModel || call.Model != "jev-1.14.0" || call.Usage.InputTokens != 900 || call.Outcome != domain.OutcomeCompleted || len(call.Sections) != 2 || call.Sections[1].Bytes == 0 {
		t.Fatalf("call = %+v, asked %q", call, fake.request.Model)
	}
	if len(staffing.Sure) != 2 || len(staffing.Unsure) != 1 {
		t.Fatalf("staffing = %+v", staffing)
	}
	plan, build := staffing.Sure[0], staffing.Sure[1]
	if plan.Agent != "planner" || plan.Complexity.Score != 3 || !slices.Equal(plan.Skills, []string{"conventions"}) {
		t.Fatalf("a rule's stage keeps its agent and skills, and a low score confidence does not escalate: %+v", plan)
	}
	if build.Agent != "implementer" || build.Complexity.Score != 7 || !slices.Equal(build.Skills, []string{"conventions", "wails-frontend"}) {
		t.Fatalf("build = %+v", build)
	}
	if build.Rationale != "Jev chose implementer (p 0.91; next: test-writer, 0.09)" || !strings.Contains(build.Complexity.Rationale, JevLevels[6]) {
		t.Fatalf("the rationale must come from the numbers: %q / %q", build.Rationale, build.Complexity.Rationale)
	}
	unsure := staffing.Unsure[0]
	if unsure.Stage.ID != "check" || unsure.Pick == nil || unsure.Pick.Agent != "test-writer" || unsure.Reason != "Jev's confidence in test-writer was 0.55, under 0.70" {
		t.Fatalf("unsure = %+v", unsure)
	}
}

func TestStaffEscalatesAnAnswerGoRejects(t *testing.T) {
	registry := jevRegistry(t)
	request := jevTestRequest(registry)
	request.Stages = request.Stages[1:2]
	fake := &answering{answers: map[string]typesafe.Answer{
		"build/agent": {Type: typesafe.TypeChoice, Choice: "planner", Confidence: 0.99},
		"build/score": {Type: typesafe.TypeScore, Score: 4, Confidence: 0.9},
	}}
	staffing, _, err := Jev{Client: fake, MinConfidence: 0.7}.Staff(context.Background(), request, registry, map[string]bool{"conventions": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(staffing.Unsure) != 1 || staffing.Unsure[0].Pick != nil || !strings.Contains(staffing.Unsure[0].Reason, "read-only") {
		t.Fatalf("a read-only agent on a writable stage must escalate with no pick: %+v", staffing)
	}
}

func TestJevKeyChangesWithModelAndFloor(t *testing.T) {
	base := Jev{MinConfidence: 0.7}.Key("base")
	if base != (Jev{Model: typesafe.DefaultModel, MinConfidence: 0.7}).Key("base") {
		t.Fatal("the default model and the model named are the same key")
	}
	for _, other := range []string{Jev{Model: "jev-1.15.0", MinConfidence: 0.7}.Key("base"), Jev{MinConfidence: 0.8}.Key("base"), Jev{MinConfidence: 0.7}.Key("other"), "base"} {
		if other == base {
			t.Fatal("the key must change with the model, the floor, and the plan")
		}
	}
}

func TestJevStepScore(t *testing.T) {
	for level, want := range map[float64]int{-1: 1, 0: 1, 0.49: 1, 0.5: 2, 4.4: 5, 8.6: 10, 9: 10, 12: 10} {
		if got := JevStepScore(level); got != want {
			t.Errorf("JevStepScore(%g) = %d, want %d", level, got, want)
		}
	}
}
