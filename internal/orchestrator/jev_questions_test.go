package orchestrator_test

// How the spike asks Jev to staff a plan (docs/jev.md). The per-plan shape
// asks with the production request, orchestrator.JevRequest, so the eval
// measures what planning sends; the per-stage shape, which the note set
// aside, stays here.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// jevShape is how a plan's questions are grouped into requests.
type jevShape string

const (
	// jevPerPlan sends one request per plan: the task, the repository, and
	// every stage as state, and each stage's questions name their stage.
	jevPerPlan jevShape = "per-plan"
	// jevPerStage sends one request per agent stage, with only that stage in
	// the state.
	jevPerStage jevShape = "per-stage"
)

var jevShapes = []jevShape{jevPerPlan, jevPerStage}

// jevEvaluator is the client, or a fake of it.
type jevEvaluator interface {
	Evaluate(ctx context.Context, request typesafe.Request) (typesafe.Response, error)
}

// jevStageState is what Jev reads about a stage.
type jevStageState struct {
	Title          string            `json:"title"`
	Permission     domain.Permission `json:"permission"`
	Agent          string            `json:"agent,omitempty"`
	RequiredSkills []string          `json:"requiredSkills,omitempty"`
	After          []string          `json:"after,omitempty"`
}

func stageState(fixture jevFixture, stage orchestrator.StageBrief) jevStageState {
	state := jevStageState{Title: stage.Title, Permission: stage.Permission, Agent: stage.Agent, RequiredSkills: stage.Skills}
	// A dependency is named by its title, which says what came before;
	// its id says nothing.
	for _, id := range stage.DependsOn {
		for _, other := range fixture.Request.Stages {
			if other.ID == id {
				state.After = append(state.After, other.Title)
			}
		}
	}
	return state
}

// jevLevels is the production rubric, as a Score question's levels.
var jevLevels = func() []any {
	levels := make([]any, len(orchestrator.JevLevels))
	for index, level := range orchestrator.JevLevels {
		levels[index] = level
	}
	return levels
}()

// modeScore is the most probable level instead of the mean, as a step score.
func modeScore(probabilities map[string]float64) int {
	best, bestP := 0, -1.0
	for level, p := range probabilities {
		index, err := strconv.Atoi(level)
		if err == nil && (p > bestP || p == bestP && index < best) {
			best, bestP = index, p
		}
	}
	return min(max(best+1, 1), 10)
}

func agentOption(brief orchestrator.AgentBrief) typesafe.Option {
	description := map[string]any{"description": brief.Description}
	if len(brief.Kinds) == 0 {
		description["specializesIn"] = "general-purpose"
	} else {
		description["specializesIn"] = brief.Kinds
	}
	if len(brief.Skills) > 0 {
		description["skills"] = brief.Skills
	}
	if len(brief.Tags) > 0 {
		description["tags"] = brief.Tags
	}
	if brief.Runtime == domain.RuntimeRemote {
		description["runs"] = "outside this machine, as an advisor that sees only what the stage sends it, not the repository"
	}
	return typesafe.Option{Name: brief.Name, Description: description}
}

// extras are the skills Jev is asked about for an auto stage: those offered
// beyond the stage's required ones.
func extras(fixture jevFixture, stage orchestrator.StageBrief) []orchestrator.SkillBrief {
	if stage.Agent != "" {
		return nil
	}
	out := make([]orchestrator.SkillBrief, 0)
	for _, brief := range fixture.Request.Skills {
		if !slices.Contains(stage.Skills, brief.ID) {
			out = append(out, brief)
		}
	}
	return out
}

// stageQuestions are one stage's questions in the per-stage shape, named
// "<stage>/agent", "<stage>/score", and "<stage>/skill/<id>" as in
// production, but without naming their stage in the instructions: the state
// holds only that stage. Go answers the agent itself when only one agent is
// eligible, so no choice is asked then.
func stageQuestions(fixture jevFixture, stage orchestrator.StageBrief) map[string]typesafe.Question {
	questions := make(map[string]typesafe.Question)
	if eligible := fixture.eligible(stage); len(eligible) > 1 {
		options := make([]typesafe.Option, 0, len(eligible))
		for _, brief := range eligible {
			options = append(options, agentOption(brief))
		}
		questions[stage.ID+"/agent"] = typesafe.Choice{
			Instructions: map[string]any{
				"question": "Which agent should do this stage of the task?",
				"consider": []string{
					"the stage's own work, from its title and what the task asks of it",
					"an agent that specializes in this kind of work over a general-purpose one",
				},
			},
			Options: options,
		}
	}
	questions[stage.ID+"/score"] = typesafe.Score{
		Instructions: map[string]any{
			"question": "How hard is this stage's own work?",
			"note":     "Score the stage's work, not the whole task: a stage that only profiles, summarizes, or writes a short note is easy even in a large task, while a stage that plans or implements the task is as hard as the task.",
		},
		Levels: jevLevels,
	}
	for _, brief := range extras(fixture, stage) {
		questions[stage.ID+"/skill/"+brief.ID] = typesafe.Noul{
			Instructions: map[string]any{
				"statement": "The agent doing this stage needs this skill: its instructions cover what the stage's work touches.",
				"skill":     map[string]string{"id": brief.ID, "description": brief.Description},
			},
			True:  "The stage's work touches what the skill covers.",
			False: "The stage's work does not touch what the skill covers.",
		}
	}
	return questions
}

// jevRequests are a plan's requests in a shape.
func jevRequests(fixture jevFixture, shape jevShape, model string) []typesafe.Request {
	if shape == jevPerPlan {
		return []typesafe.Request{orchestrator.JevRequest(fixture.Request, fixture.registry(), model)}
	}
	task, repo := fixture.Request.Task, fixture.Request.Repository
	requests := make([]typesafe.Request, 0, len(fixture.Request.Stages))
	for _, stage := range fixture.Request.Stages {
		requests = append(requests, typesafe.Request{
			Model: model, State: map[string]any{"task": task, "repository": repo, "stage": stageState(fixture, stage)},
			Questions: stageQuestions(fixture, stage),
		})
	}
	return requests
}

// jevStageAnswer is what Jev said about one stage. Asked is false when Go
// chose the agent because only one was eligible, or the rule named it.
type jevStageAnswer struct {
	Agent           string             `json:"agent"`
	Asked           bool               `json:"asked"`
	AgentConfidence float64            `json:"agentConfidence"`
	AgentOdds       map[string]float64 `json:"agentOdds,omitempty"`
	Level           float64            `json:"level"`
	Score           int                `json:"score"`
	ModeScore       int                `json:"modeScore"`
	ScoreConfidence float64            `json:"scoreConfidence"`
	Skills          map[string]float64 `json:"skills,omitempty"`
}

// jevPlanAnswer is one shape's answers for one plan.
type jevPlanAnswer struct {
	Stages      map[string]jevStageAnswer `json:"stages"`
	Requests    int                       `json:"requests"`
	InputTokens int                       `json:"inputTokens"`
	// RequestBytes is the encoded state and questions, which #24's byte
	// budgets assume TypeSafe reads at two bytes a token.
	RequestBytes int           `json:"requestBytes"`
	Model        string        `json:"model"`
	Wall         time.Duration `json:"wall"`
}

// askJev asks a plan's questions in a shape. Requests in one plan run one
// after another, so Wall is what a plan would wait.
func askJev(ctx context.Context, client jevEvaluator, fixture jevFixture, shape jevShape, model string) (jevPlanAnswer, error) {
	plan := jevPlanAnswer{Stages: map[string]jevStageAnswer{}}
	started := time.Now()
	answers := map[string]typesafe.Answer{}
	for _, request := range jevRequests(fixture, shape, model) {
		encoded, err := json.Marshal(map[string]any{"state": request.State, "questions": request.Questions})
		if err != nil {
			return jevPlanAnswer{}, fmt.Errorf("%s %s: %w", fixture.Name, shape, err)
		}
		plan.RequestBytes += len(encoded)
		response, err := client.Evaluate(ctx, request)
		if err != nil {
			return jevPlanAnswer{}, fmt.Errorf("%s %s: %w", fixture.Name, shape, err)
		}
		plan.Requests++
		plan.InputTokens += response.Usage.InputTokens
		plan.Model = response.Model
		for name, answer := range response.Answers {
			answers[name] = answer
		}
	}
	plan.Wall = time.Since(started)
	for _, stage := range fixture.Request.Stages {
		answer := jevStageAnswer{Skills: map[string]float64{}}
		if choice, ok := answers[stage.ID+"/agent"]; ok {
			answer.Agent, answer.Asked, answer.AgentConfidence, answer.AgentOdds = choice.Choice, true, choice.Confidence, choice.Probabilities
		} else if stage.Agent != "" {
			answer.Agent, answer.AgentConfidence = stage.Agent, 1
		} else if eligible := fixture.eligible(stage); len(eligible) == 1 {
			answer.Agent, answer.AgentConfidence = eligible[0].Name, 1
		}
		score, ok := answers[stage.ID+"/score"]
		if !ok {
			return jevPlanAnswer{}, fmt.Errorf("%s: no score for stage %q", fixture.Name, stage.ID)
		}
		answer.Level, answer.Score, answer.ModeScore, answer.ScoreConfidence = score.Score, orchestrator.JevStepScore(score.Score), modeScore(score.Probabilities), score.Confidence
		for _, brief := range extras(fixture, stage) {
			if noul, ok := answers[stage.ID+"/skill/"+brief.ID]; ok {
				answer.Skills[brief.ID] = noul.Noul
			}
		}
		plan.Stages[stage.ID] = answer
	}
	return plan, nil
}

// jevSkills is a stage's skill set under a strategy and threshold:
// "ask" takes every extra Jev rates at or over it; "declared" keeps the
// chosen agent's declared skills and takes the other extras Jev rates at or
// over it.
func jevSkills(fixture jevFixture, stage orchestrator.StageBrief, answer jevStageAnswer, strategy string, threshold float64) []string {
	skills := append([]string(nil), stage.Skills...)
	if stage.Agent != "" {
		return sorted(skills)
	}
	var declared []string
	for _, brief := range fixture.Request.Agents {
		if brief.Name == answer.Agent && brief.Runtime != domain.RuntimeRemote {
			declared = brief.Skills
		}
	}
	for _, brief := range extras(fixture, stage) {
		keep := answer.Skills[brief.ID] >= threshold
		if strategy == "declared" && slices.Contains(declared, brief.ID) {
			keep = true
		}
		if keep {
			skills = append(skills, brief.ID)
		}
	}
	return sorted(skills)
}
