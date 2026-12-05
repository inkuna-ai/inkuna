package planner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/rules"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// fakeJev answers every question it is asked: each stage's agent from
// agents, every score at level, and each skill at its probability in skills.
type fakeJev struct {
	calls   int
	request typesafe.Request
	agents  map[string]typesafe.Answer
	level   float64
	skills  map[string]float64
	err     error
}

func (fake *fakeJev) Evaluate(_ context.Context, request typesafe.Request) (typesafe.Response, error) {
	fake.calls++
	fake.request = request
	if fake.err != nil {
		return typesafe.Response{}, fake.err
	}
	answers := make(map[string]typesafe.Answer, len(request.Questions))
	for name, question := range request.Questions {
		stage, rest, _ := strings.Cut(name, "/")
		switch question.(type) {
		case typesafe.Choice:
			answers[name] = fake.agents[stage]
		case typesafe.Score:
			answers[name] = typesafe.Answer{Type: typesafe.TypeScore, Score: fake.level, Confidence: 0.8}
		case typesafe.Noul:
			answers[name] = typesafe.Answer{Type: typesafe.TypeNoul, Noul: fake.skills[strings.TrimPrefix(rest, "skill/")]}
		}
	}
	return typesafe.Response{Model: typesafe.DefaultModel, Answers: answers, Usage: typesafe.Usage{InputTokens: 1362}}, nil
}

func chose(name string, confidence float64, next string) typesafe.Answer {
	return typesafe.Answer{Type: typesafe.TypeChoice, Choice: name, Confidence: confidence, Probabilities: map[string]float64{name: confidence, next: 1 - confidence}}
}

// twoAutoStages plans, then implements; both are left to staffing.
const twoAutoStages = `version: 1
rules: []
default:
  stages:
    - id: plan
      title: Plan the change
      kind: agent
      agent: auto
      permission: read-only
    - id: worker
      title: Implement the change
      kind: agent
      agent: auto
      permission: worktree-write
      dependsOn: [plan]
    - id: approval
      kind: approval
      dependsOn: [worker]
`

// sureJev is sure about both stages.
func sureJev() *fakeJev {
	return &fakeJev{
		agents: map[string]typesafe.Answer{"plan": chose("planner", 0.93, "researcher"), "worker": chose("implementer", 0.91, "test-writer")},
		level:  4.4, skills: map[string]float64{"go": 0.9, "security-review": 0.2},
	}
}

func llmFor(stageIDs ...string) *fakeRemote {
	decision := orchestrator.Decision{}
	for _, id := range stageIDs {
		agentName := map[string]string{"plan": "researcher", "worker": "test-writer"}[id]
		decision.Assignments = append(decision.Assignments, orchestrator.Assignment{
			StageID: id, Agent: agentName, Complexity: domain.ComplexityAssessment{Score: 7, Rationale: "the LLM's score"}, Rationale: "the LLM's choice",
		})
	}
	return &fakeRemote{decision: decision}
}

func jevPlan(t *testing.T, jev *fakeJev, remote orchestrator.Remote, edit func(*Input)) Result {
	t.Helper()
	document, err := rules.Parse(twoAutoStages)
	if err != nil {
		t.Fatal(err)
	}
	input := Input{
		Task: testTask(domain.TaskImplementation), Skills: packages(), Rules: document, Registry: agent.NewRegistry(agent.BuiltIn()),
		DefaultRuntime: domain.RuntimeClaude, Orchestrator: remote, Options: orchestrator.Options{Runtime: domain.RuntimeClaude, RunID: "orchestrator-task"},
		Jev: &orchestrator.Jev{Client: jev, MinConfidence: orchestrator.DefaultJevMinConfidence},
	}
	if edit != nil {
		edit(&input)
	}
	result, err := Build(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func step(t *testing.T, result Result, id string) domain.WorkflowStep {
	t.Helper()
	for _, candidate := range result.Workflow.Steps {
		if candidate.ID == id {
			return candidate
		}
	}
	t.Fatalf("no step %q", id)
	return domain.WorkflowStep{}
}

func TestJevStaffsEveryStageItIsSureAboutWithoutTheLLM(t *testing.T) {
	jev, remote := sureJev(), llmFor()
	var events []domain.RunEvent
	result := jevPlan(t, jev, remote, func(input *Input) {
		input.Sink = func(event domain.RunEvent) error { events = append(events, event); return nil }
	})
	if remote.called || result.Staffing != nil {
		t.Fatal("no stage was unsure, so the LLM must not be called")
	}
	if jev.calls != 1 || result.Jev == nil || result.Jev.Usage.InputTokens != 1362 || result.Jev.Model != typesafe.DefaultModel || result.Jev.Outcome != domain.OutcomeCompleted {
		t.Fatalf("one Jev call must be reported: calls=%d %+v", jev.calls, result.Jev)
	}
	if !result.Orchestrated || !slices.Contains(result.Notes, "Staffed 2 agent stages: Jev 2.") {
		t.Fatalf("the plan must say Jev staffed both stages: %v", result.Notes)
	}
	plan, worker := step(t, result, "plan"), step(t, result, "worker")
	if plan.Agent != "planner" || worker.Agent != "implementer" || worker.Complexity.Score != 5 {
		t.Fatalf("Jev's answers were not applied: %+v %+v", plan, worker)
	}
	if got := worker.Metadata["assignment"]; got != "Jev chose implementer (p 0.91; next: test-writer, 0.09)" {
		t.Fatalf("rationale = %q", got)
	}
	if !slices.Contains(worker.SelectedSkills, "go") || slices.Contains(worker.SelectedSkills, "security-review") {
		t.Fatalf("a skill is given only at 0.7 or more: %v", worker.SelectedSkills)
	}
	if len(events) != 2 || events[1].Kind != domain.EventComplete || events[1].Usage == nil || !strings.Contains(events[1].Summary, typesafe.DefaultModel) {
		t.Fatalf("the Jev call must join the planning events: %+v", events)
	}
	for _, event := range events {
		if strings.Contains(event.Summary, "Plan the change") || event.Payload != nil {
			t.Fatalf("planning events must not carry the state: %+v", event)
		}
	}
}

func TestOnlyTheStageJevIsUnsureAboutReachesTheLLM(t *testing.T) {
	jev := sureJev()
	jev.agents["plan"] = chose("planner", 0.46, "researcher")
	remote := llmFor("plan")
	result := jevPlan(t, jev, remote, nil)
	if !remote.called || len(remote.request.Stages) != 1 || remote.request.Stages[0].ID != "plan" {
		t.Fatalf("the LLM must get only the unsure stage: %+v", remote.request.Stages)
	}
	if plan, worker := step(t, result, "plan"), step(t, result, "worker"); plan.Agent != "researcher" || plan.Complexity.Score != 7 || worker.Agent != "implementer" {
		t.Fatalf("the plan must merge the LLM's stage with Jev's: %+v %+v", plan, worker)
	}
	notes := strings.Join(result.Notes, "\n")
	if !strings.Contains(notes, `Stage "plan" went to the orchestrator: Jev's confidence in planner was 0.46, under 0.70.`) || !strings.Contains(notes, "Staffed 2 agent stages: Jev 1, the orchestrator 1.") {
		t.Fatalf("the notes must say why the stage escalated and who staffed what: %v", result.Notes)
	}
	if result.Staffing == nil || result.Jev == nil {
		t.Fatal("both calls must be reported")
	}
}

func TestWhenJevFailsTheLLMStaffsEveryStage(t *testing.T) {
	jev := &fakeJev{err: errors.New("TypeSafe is unreachable")}
	remote := llmFor("plan", "worker")
	result := jevPlan(t, jev, remote, nil)
	if len(remote.request.Stages) != 2 || step(t, result, "worker").Agent != "test-writer" {
		t.Fatalf("the LLM must staff every stage: %+v", remote.request.Stages)
	}
	if result.Jev == nil || result.Jev.Outcome != domain.OutcomeFailed || !strings.Contains(strings.Join(result.Notes, "\n"), "Jev failed, so the orchestrator staffs every stage") {
		t.Fatalf("the failed Jev call must be reported and noted: %+v %v", result.Jev, result.Notes)
	}
}

func TestWhenJevAndTheLLMBothFailStaffingFallsBack(t *testing.T) {
	jev := &fakeJev{err: errors.New("TypeSafe is unreachable")}
	remote := &fakeRemote{err: errors.New("claude unavailable")}
	result := jevPlan(t, jev, remote, nil)
	if result.Orchestrated || step(t, result, "worker").Agent != "implementer" || !strings.Contains(step(t, result, "worker").Complexity.Rationale, "deterministic") {
		t.Fatalf("both failing must fall back deterministically: %+v", result)
	}
}

func TestJevsUnsurePickStandsWhenTheLLMFails(t *testing.T) {
	jev := sureJev()
	jev.agents["plan"] = chose("researcher", 0.5, "planner")
	result := jevPlan(t, jev, &fakeRemote{err: errors.New("claude unavailable")}, nil)
	plan := step(t, result, "plan")
	if plan.Agent != "researcher" || !strings.HasPrefix(plan.Complexity.Rationale, "Jev scored") {
		t.Fatalf("Jev's pick must win over the fallback: %+v", plan)
	}
	if !slices.Contains(result.Notes, "Staffed 2 agent stages: Jev 1, Jev's unsure pick 1.") {
		t.Fatalf("notes = %v", result.Notes)
	}
}

func TestAJevAnswerGoRejectsEscalates(t *testing.T) {
	jev := sureJev()
	jev.agents["worker"] = chose("ghost", 0.99, "implementer")
	remote := llmFor("worker")
	result := jevPlan(t, jev, remote, nil)
	if len(remote.request.Stages) != 1 || remote.request.Stages[0].ID != "worker" || step(t, result, "worker").Agent != "test-writer" {
		t.Fatalf("a rejected answer must go to the LLM: %+v", remote.request.Stages)
	}
	if !strings.Contains(strings.Join(result.Notes, "\n"), `Stage "worker" went to the orchestrator: Go rejected Jev's answer`) {
		t.Fatalf("notes = %v", result.Notes)
	}
	// With no LLM either, a rejected answer has no pick to stand, so the
	// fallback staffs that stage alone.
	result = jevPlan(t, jev, &fakeRemote{err: errors.New("claude unavailable")}, nil)
	if step(t, result, "worker").Agent != "implementer" || step(t, result, "plan").Agent != "planner" || !result.Orchestrated {
		t.Fatalf("the fallback must staff only the rejected stage: %+v", result.Workflow.Steps)
	}
}

func TestJevIsNeverCalledWhenTheOrchestratorIsDisabled(t *testing.T) {
	jev := sureJev()
	jevPlan(t, jev, llmFor(), func(input *Input) { input.Disabled = true })
	if jev.calls != 0 {
		t.Fatal("orchestrator.disabled turns Jev off too")
	}
	// Without a key there is no Jev; the LLM staffs as it always did.
	remote := llmFor("plan", "worker")
	result := jevPlan(t, jev, remote, func(input *Input) { input.Jev = nil })
	if jev.calls != 0 || len(remote.request.Stages) != 2 || result.Jev != nil {
		t.Fatalf("without Jev the LLM must staff every stage: calls=%d", jev.calls)
	}
}

func TestJevStaffsWithoutAnLLMRuntime(t *testing.T) {
	jev := sureJev()
	jev.agents["plan"] = chose("researcher", 0.5, "planner")
	result := jevPlan(t, jev, nil, nil)
	if jev.calls != 1 || step(t, result, "plan").Agent != "researcher" || !result.Orchestrated {
		t.Fatalf("Jev must staff when no LLM runtime is available: %+v", result)
	}
}

func TestACachedDecisionIsNotReusedOnceJevChanges(t *testing.T) {
	cache := &memoryCache{decisions: map[string]orchestrator.Decision{}, at: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	jev := sureJev()
	plan := func(model string, floor float64, withJev bool) Result {
		return jevPlan(t, jev, llmFor(), func(input *Input) {
			input.Cache = cache
			input.Jev.Model, input.Jev.MinConfidence = model, floor
			if !withJev {
				input.Jev = nil
				input.Orchestrator = llmFor("plan", "worker")
			}
		})
	}
	if first := plan("", 0.7, true); jev.calls != 1 || !first.Reused.IsZero() || len(cache.decisions) != 1 {
		t.Fatalf("the first plan must ask Jev and keep its decision: calls=%d kept=%d", jev.calls, len(cache.decisions))
	}
	if again := plan("", 0.7, true); jev.calls != 1 || !again.Reused.Equal(cache.at) || again.Jev != nil {
		t.Fatalf("an identical plan must reuse the decision: calls=%d", jev.calls)
	}
	for index, change := range []struct {
		model   string
		floor   float64
		withJev bool
	}{{"jev-1.15.0", 0.7, true}, {"", 0.8, true}, {"", 0.7, false}} {
		calls := jev.calls
		if result := plan(change.model, change.floor, change.withJev); !result.Reused.IsZero() {
			t.Fatalf("change %d must not reuse the decision", index)
		}
		if change.withJev && jev.calls != calls+1 {
			t.Fatalf("change %d must ask Jev again", index)
		}
	}
}

func TestAnUnsureStageThatFellBackIsNotKept(t *testing.T) {
	cache := &memoryCache{decisions: map[string]orchestrator.Decision{}}
	jev := sureJev()
	jev.agents["plan"] = chose("researcher", 0.5, "planner")
	jevPlan(t, jev, &fakeRemote{err: errors.New("claude unavailable")}, func(input *Input) { input.Cache = cache })
	if len(cache.decisions) != 0 {
		t.Fatal("a decision that stood on an unsure pick must be asked for again")
	}
}
