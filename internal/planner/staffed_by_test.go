package planner

import (
	"context"
	"encoding/json"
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

// staffedBy is a step's provenance in one string, for comparing.
func staffedBy(step domain.WorkflowStep) string {
	encoded, _ := json.Marshal(struct {
		By      domain.StaffedBy `json:"by"`
		Runtime domain.Runtime   `json:"runtime,omitempty"`
		Jev     *domain.JevPick  `json:"jev,omitempty"`
	}{step.StaffedBy, step.StaffedRuntime, step.Jev})
	return string(encoded)
}

func TestEveryCascadePathSaysWhoStaffedEachStep(t *testing.T) {
	// The confidence is apart from the probability, so neither can pass for
	// the other.
	unsure := typesafe.Answer{Type: typesafe.TypeChoice, Choice: "planner", Confidence: 0.42, Probabilities: map[string]float64{"planner": 0.5, "researcher": 0.25, "reviewer": 0.25}}
	const (
		sureWorker   = `{"by":"jev","jev":{"agent":"implementer","probability":0.75,"confidence":0.75,"runnerUp":"test-writer","runnerUpProbability":0.25,"complexityConfidence":0.8,"model":"jev-1.14.0"}}`
		unsurePick   = `{"by":"jev","jev":{"agent":"planner","probability":0.5,"confidence":0.42,"runnerUp":"researcher","runnerUpProbability":0.25,"complexityConfidence":0.8,"model":"jev-1.14.0","unsure":true}}`
		escalated    = `{"by":"orchestrator","runtime":"claude","jev":{"agent":"planner","probability":0.5,"confidence":0.42,"runnerUp":"researcher","runnerUpProbability":0.25,"model":"jev-1.14.0","unsure":true}}`
		orchestrated = `{"by":"orchestrator","runtime":"claude"}`
		fellBack     = `{"by":"fallback"}`
	)
	down := func() *fakeRemote { return &fakeRemote{err: errors.New("claude unavailable")} }
	for _, test := range []struct {
		name         string
		plan         *typesafe.Answer
		jevErr       error
		remote       orchestrator.Remote
		edit         func(*Input)
		wantPlan     string
		wantWorker   string
		orchestrated bool
	}{
		{name: "the orchestrator takes the unsure stage", plan: &unsure, remote: llmFor("plan"), wantPlan: escalated, wantWorker: sureWorker, orchestrated: true},
		{name: "Jev's unsure pick stands", plan: &unsure, remote: down(), wantPlan: unsurePick, wantWorker: sureWorker, orchestrated: true},
		{name: "the orchestrator takes an answer Go rejects", plan: &typesafe.Answer{Type: typesafe.TypeChoice, Choice: "ghost", Confidence: 0.9}, remote: llmFor("plan"), wantPlan: orchestrated, wantWorker: sureWorker, orchestrated: true},
		{name: "the fallback takes an answer Go rejects", plan: &typesafe.Answer{Type: typesafe.TypeChoice, Choice: "ghost", Confidence: 0.9}, remote: down(), wantPlan: fellBack, wantWorker: sureWorker, orchestrated: true},
		{name: "Jev fails", jevErr: errors.New("unreachable"), remote: llmFor("plan", "worker"), wantPlan: orchestrated, wantWorker: orchestrated, orchestrated: true},
		{name: "Jev and the orchestrator fail", jevErr: errors.New("unreachable"), remote: down(), wantPlan: fellBack, wantWorker: fellBack},
		{name: "no Jev", remote: llmFor("plan", "worker"), edit: func(input *Input) { input.Jev = nil }, wantPlan: orchestrated, wantWorker: orchestrated, orchestrated: true},
		{name: "disabled", remote: llmFor(), edit: func(input *Input) { input.Disabled = true }, wantPlan: fellBack, wantWorker: fellBack},
	} {
		t.Run(test.name, func(t *testing.T) {
			jev := sureJev()
			jev.err = test.jevErr
			jev.agents["worker"] = chose("implementer", 0.75, "test-writer")
			if test.plan != nil {
				jev.agents["plan"] = *test.plan
			}
			result := jevPlan(t, jev, test.remote, test.edit)
			if got := staffedBy(step(t, result, "plan")); got != test.wantPlan {
				t.Errorf("plan:\n got %s\nwant %s", got, test.wantPlan)
			}
			if got := staffedBy(step(t, result, "worker")); got != test.wantWorker {
				t.Errorf("worker:\n got %s\nwant %s", got, test.wantWorker)
			}
			if got := staffedBy(step(t, result, "approval")); got != `{"by":""}` {
				t.Errorf("a step without an agent has no provenance: %s", got)
			}
			if result.Orchestrated != test.orchestrated || result.Workflow.Orchestrated != test.orchestrated {
				t.Errorf("orchestrated = %v, want %v", result.Orchestrated, test.orchestrated)
			}
		})
	}
}

// A stage whose agent the rule names is the rule's, whoever scored it, and
// the note counts only the stages that were staffed.
func TestARuleNamedStageIsTheRulesWhoeverScoresIt(t *testing.T) {
	plan := func(jev *fakeJev, remote orchestrator.Remote) Result {
		t.Helper()
		input := Input{
			Task: testTask(domain.TaskImplementation), Skills: packages(), Rules: scoringRules(t), Registry: scoringRegistry(),
			DefaultRuntime: domain.RuntimeClaude, Orchestrator: remote,
		}
		if jev != nil {
			input.Jev = &orchestrator.Jev{Client: jev, MinConfidence: orchestrator.DefaultJevMinConfidence}
		}
		result, err := Build(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		if research, notes := step(t, result, "research"), step(t, result, "notes"); staffedBy(research) != `{"by":"rule"}` || staffedBy(notes) != `{"by":"rule"}` {
			t.Fatalf("rule stages: %s %s", staffedBy(research), staffedBy(notes))
		}
		return result
	}
	sure := &fakeJev{agents: map[string]typesafe.Answer{"implement": chose("implementer", 0.9, "test-writer")}, level: 4}
	if result := plan(sure, nil); step(t, result, "implement").StaffedBy != domain.StaffedByJev || !slices.Contains(result.Notes, "Staffed 1 agent stage: Jev 1.") {
		t.Errorf("only the auto stage is Jev's: %v", result.Notes)
	}
	// Jev scored the rule's stages, but no model staffed one.
	rejected := &fakeJev{agents: map[string]typesafe.Answer{"implement": chose("ghost", 0.9, "test-writer")}, level: 4}
	if result := plan(rejected, nil); step(t, result, "implement").StaffedBy != domain.StaffedByFallback || result.Orchestrated {
		t.Errorf("the fallback staffed the only auto stage: orchestrated=%v", result.Orchestrated)
	}
	if result := plan(nil, nil); step(t, result, "implement").StaffedBy != domain.StaffedByFallback || result.Orchestrated {
		t.Error("without a model the auto stage is the fallback's")
	}
}

func TestAModelCannotClaimWhoStaffedAStage(t *testing.T) {
	remote := llmFor("plan", "worker")
	for index := range remote.decision.Assignments {
		assignment := &remote.decision.Assignments[index]
		assignment.StaffedBy, assignment.StaffedRuntime, assignment.Jev = domain.StaffedByJev, domain.RuntimeCodex, &domain.JevPick{Probability: 1}
	}
	remote.decision.Assignments[1].StaffedBy = domain.StaffedByRule
	result := jevPlan(t, nil, remote, func(input *Input) { input.Jev = nil })
	for _, id := range []string{"plan", "worker"} {
		if got := staffedBy(step(t, result, id)); got != `{"by":"orchestrator","runtime":"claude"}` {
			t.Errorf("%s: %s", id, got)
		}
	}
}

func TestAReusedDecisionKeepsWhoStaffedEachStep(t *testing.T) {
	cache := &memoryCache{decisions: map[string]orchestrator.Decision{}, at: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	jev := sureJev()
	jev.agents["plan"] = chose("planner", 0.46, "researcher")
	plan := func() Result {
		return jevPlan(t, jev, llmFor("plan"), func(input *Input) { input.Cache = cache })
	}
	first, again := plan(), plan()
	if again.Reused.IsZero() {
		t.Fatal("the second plan must reuse the decision")
	}
	for _, id := range []string{"plan", "worker"} {
		if was, is := staffedBy(step(t, first, id)), staffedBy(step(t, again, id)); was != is || step(t, again, id).Jev == nil {
			t.Errorf("%s: was %s, reused as %s", id, was, is)
		}
	}

	// A decision kept before this was recorded could be Jev's or the
	// orchestrator's, so it is asked for again.
	forget := func() {
		for _, decision := range cache.decisions {
			for index := range decision.Assignments {
				assignment := &decision.Assignments[index]
				assignment.StaffedBy, assignment.StaffedRuntime, assignment.Jev = "", "", nil
			}
		}
	}
	forget()
	calls := jev.calls
	if result := plan(); !result.Reused.IsZero() || jev.calls != calls+1 || step(t, result, "worker").StaffedBy != domain.StaffedByJev {
		t.Errorf("an old decision made with Jev must be asked for again: %+v", result.Notes)
	}

	// Without Jev it can only be the orchestrator's, so it is still reused.
	cache.decisions = map[string]orchestrator.Decision{}
	remote := llmFor("plan", "worker")
	withoutJev := func() Result {
		return jevPlan(t, nil, remote, func(input *Input) { input.Jev, input.Cache = nil, cache })
	}
	withoutJev()
	forget()
	remote.called = false
	if result := withoutJev(); remote.called || result.Reused.IsZero() || staffedBy(step(t, result, "worker")) != `{"by":"orchestrator","runtime":"claude"}` {
		t.Errorf("an old decision made without Jev must be reused as the orchestrator's: %s", staffedBy(step(t, result, "worker")))
	}
}

func TestTheOnlyAgentThatCanServeHasNoProbability(t *testing.T) {
	document, err := rules.Parse(twoAutoStages)
	if err != nil {
		t.Fatal(err)
	}
	var one []agent.Definition
	for _, definition := range agent.BuiltIn() {
		if definition.Name == "implementer" || definition.Name == agent.Orchestrator {
			one = append(one, definition)
		}
	}
	result := jevPlan(t, sureJev(), nil, func(input *Input) { input.Rules, input.Registry = document, agent.NewRegistry(one) })
	if got := staffedBy(step(t, result, "worker")); got != `{"by":"jev","jev":{"agent":"implementer","complexityConfidence":0.8,"model":"jev-1.14.0"}}` {
		t.Errorf("Jev was not asked to choose, so it has no number to show: %s", got)
	}
}

func TestAnApprovalEditMarksTheStepTheUsers(t *testing.T) {
	registry := agent.NewRegistry(agent.BuiltIn())
	available := map[string]bool{"go": true, "security-review": true}
	worker := step(t, jevPlan(t, sureJev(), nil, nil), "worker")
	planned := staffedBy(worker)

	edited := worker
	if err := Restaff(&edited, Edit{Agent: "test-writer", Runtime: domain.RuntimeClaude, Score: worker.Complexity.Score}, registry, available, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := staffedBy(edited); got != `{"by":"user"}` {
		t.Errorf("another agent is the user's, without Jev's numbers: %s", got)
	}

	// Another runtime leaves the choice Jev's.
	same := worker
	if err := Restaff(&same, Edit{Agent: worker.Agent, Runtime: domain.RuntimeCodex, Score: worker.Complexity.Score}, registry, available, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := staffedBy(same); got != planned {
		t.Errorf("the agent is still Jev's: %s", got)
	}

	// So does another score, less how sure Jev was of its own.
	rescored := worker
	if err := Restaff(&rescored, Edit{Agent: worker.Agent, Runtime: domain.RuntimeClaude, Score: worker.Complexity.Score + 1}, registry, available, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := staffedBy(rescored); strings.Contains(got, "complexityConfidence") || rescored.Jev == nil || rescored.Jev.Probability != worker.Jev.Probability {
		t.Errorf("the score is the user's and the agent Jev's: %s", got)
	}
	if staffedBy(worker) != planned {
		t.Error("restaffing must not change the planned step")
	}
}
