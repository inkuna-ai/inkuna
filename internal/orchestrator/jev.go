package orchestrator

// Jev, TypeSafe's judgment model, staffs a plan first: it answers typed
// questions with probabilities instead of text, so Go can tell the stages it
// is sure about from those it is not, and send only the unsure ones to the
// LLM orchestrator. docs/jev.md measured the question design, the state, and
// the confidence floor this file builds.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/clock"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

const (
	// DefaultJevMinConfidence is the agent floor docs/jev.md chose: Jev made
	// no wrong pick, and 0.7 sends about one choice in ten to the LLM.
	DefaultJevMinConfidence = 0.7
	// JevSkillThreshold is how likely Jev must rate a skill to give it. At
	// 0.7 every stage's whole skill set matched the hand labels.
	JevSkillThreshold = 0.7
	// jevQuestions names the question design. Changing the questions, the
	// rubric, or the threshold changes it, so a decision cached under the old
	// design is not reused.
	jevQuestions = "jev-questions/1"
)

// JevLevels is the complexity rubric. Jev counts levels from 0, so level i is
// step score i+1, and the bands match the LLM orchestrator's instructions:
// 1 to 3 narrow, 4 to 7 ordinary, 8 to 10 hard.
var JevLevels = []string{
	"Mechanical: a lookup, a rename, or a one-line change.",
	"Narrow: a short doc change, or a one-file edit that follows an existing pattern.",
	"Small: a few related edits in one place, or a short summary of work already done.",
	"Ordinary and small: a feature or fix in a few files with an obvious approach, or a review of a small diff.",
	"Ordinary: a feature or fix across a few files, a review of a moderate diff, or research that traces one code path.",
	"Ordinary but harder: the cause is unknown, or the tests must be designed.",
	"Demanding: changes across packages with compatibility to keep, or a large review.",
	"Hard: cross-cutting or architectural, security-sensitive, concurrent, or a data migration.",
	"Very hard: a defect or a design that spans subsystems, where mistakes are costly.",
	"Open design where a wrong answer is costly.",
}

// JevStepScore maps Jev's probability-weighted mean level to a 1 to 10 step
// score. The mean was closer to the labels than the most probable level.
func JevStepScore(level float64) int {
	return min(max(int(math.Round(level))+1, 1), 10)
}

// Evaluator answers TypeSafe requests: the typesafe client, or a fake.
type Evaluator interface {
	Evaluate(ctx context.Context, request typesafe.Request) (typesafe.Response, error)
}

// Jev staffs with TypeSafe's judgment model.
type Jev struct {
	Client Evaluator
	// Model is the Jev model asked; empty is typesafe.DefaultModel.
	Model string
	// MinConfidence is the agent floor: a stage whose agent answer is less
	// sure than this goes to the LLM orchestrator. Zero escalates none.
	MinConfidence float64
	// Clock stamps when a call started and finished; nil is clock.System.
	Clock clock.Clock
}

// JevCall is one Jev call, for the planning events and usage. It holds
// neither the state sent nor the key.
type JevCall struct {
	// Model is the versioned model that answered, or the one asked when the
	// call failed.
	Model string
	Usage domain.Usage
	// Confidence is exact for the tokens TypeSafe reported, and none for a
	// call that failed before it answered.
	Confidence string
	// Sections are the encoded sizes of the state and the questions.
	Sections   []domain.PromptSection
	Outcome    string
	StartedAt  time.Time
	FinishedAt time.Time
	// Err is why the call failed, nil when Jev answered. Settings shows a
	// rejected key or an unreachable TypeSafe from it; TypeSafe's client
	// keeps the key out of it.
	Err error
}

// JevStaffing is Jev's staffing of a plan.
type JevStaffing struct {
	// Sure are the validated assignments of the stages Jev is sure about, in
	// stage order: every stage a rule staffed, which Jev only scores, and
	// every auto stage whose agent answer reached the floor.
	Sure []Assignment
	// Unsure are the stages for the LLM orchestrator, in stage order.
	Unsure []Escalation
}

// Escalation is a stage Jev is unsure about.
type Escalation struct {
	Stage  StageBrief
	Reason string
	// Pick is Jev's validated assignment, which stands when the LLM cannot
	// staff the stage: on escalated stages Jev was right every time and the
	// fallback rarely. It is nil when Jev had no valid answer.
	Pick *Assignment
}

func (jev Jev) model() string {
	if jev.Model == "" {
		return typesafe.DefaultModel
	}
	return jev.Model
}

// Key extends an orchestrator.Key with what shapes Jev's part of a decision:
// that Jev ran, its model, the floor, and the question design. Changing any
// of them asks again instead of reusing a decision.
func (jev Jev) Key(base string) string {
	hash := sha256.New()
	for _, part := range []string{base, "jev", jev.model(), strconv.FormatFloat(jev.MinConfidence, 'g', -1, 64), strconv.FormatFloat(JevSkillThreshold, 'g', -1, 64), jevQuestions} {
		_, _ = fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// JevCandidates are the agents Jev may choose from for a stage: the
// request's agents, which come specialists first, less those Validate would
// refuse. A writable stage gets only writable agents, a remote agent is
// offered only when it is marked auto and only for a read-only stage, and
// the orchestrator is never offered.
func JevCandidates(stage StageBrief, agents []AgentBrief, registry agent.Registry) []AgentBrief {
	candidates := make([]AgentBrief, 0, len(agents))
	for _, brief := range agents {
		definition, ok := registry.Get(brief.Name)
		if !ok || definition.Name == agent.Orchestrator {
			continue
		}
		if stage.Permission == domain.PermissionWorktree && (definition.Permission != domain.PermissionWorktree || definition.Remote()) {
			continue
		}
		if definition.Remote() && !definition.Auto {
			continue
		}
		candidates = append(candidates, brief)
	}
	return candidates
}

// jevStage is what Jev reads about a stage. Its dependencies are named by
// title, which says what came before; an id says nothing.
type jevStage struct {
	ID             string            `json:"id"`
	Title          string            `json:"title"`
	Permission     domain.Permission `json:"permission"`
	Agent          string            `json:"agent,omitempty"`
	RequiredSkills []string          `json:"requiredSkills,omitempty"`
	After          []string          `json:"after,omitempty"`
}

// jevState is the state of a plan's one request: what the LLM orchestrator
// gets, less what Jev doesn't need. The routing table and the instructions
// are left out; the rubric takes their place, and text irrelevant to a
// question lowers Jev's accuracy. The fields are in the order docs/jev.md
// measured: Jev's answers moved when the task came first.
type jevState struct {
	Repository RepositoryBrief `json:"repository"`
	Stages     []jevStage      `json:"stages"`
	Task       TaskBrief       `json:"task"`
}

// JevRequest is the TypeSafe request for a plan: one request with every
// stage in the state, each question naming its stage. A stage gets
// "<stage>/agent", a choice, when it is auto and more than one agent is
// eligible; "<stage>/score" always; and "<stage>/skill/<id>", a noul, for
// each skill offered beyond its required ones when it is auto.
func JevRequest(request Request, registry agent.Registry, model string) typesafe.Request {
	titles := make(map[string]string, len(request.Stages))
	for _, stage := range request.Stages {
		titles[stage.ID] = stage.Title
	}
	state := jevState{Repository: request.Repository, Stages: make([]jevStage, 0, len(request.Stages)), Task: request.Task}
	questions := make(map[string]typesafe.Question)
	for _, stage := range request.Stages {
		brief := jevStage{ID: stage.ID, Title: stage.Title, Permission: stage.Permission, Agent: stage.Agent, RequiredSkills: stage.Skills}
		for _, id := range stage.DependsOn {
			if title, ok := titles[id]; ok {
				brief.After = append(brief.After, title)
			}
		}
		state.Stages = append(state.Stages, brief)
		for name, question := range jevStageQuestions(stage, request, registry) {
			questions[name] = question
		}
	}
	return typesafe.Request{Model: model, State: state, Questions: questions}
}

func jevStageQuestions(stage StageBrief, request Request, registry agent.Registry) map[string]typesafe.Question {
	questions := make(map[string]typesafe.Question)
	named := func(instructions map[string]any) map[string]any {
		instructions["stage"] = stage.ID
		return instructions
	}
	if stage.Agent == "" {
		if candidates := JevCandidates(stage, request.Agents, registry); len(candidates) > 1 {
			options := make([]typesafe.Option, 0, len(candidates))
			for _, brief := range candidates {
				options = append(options, jevOption(brief))
			}
			questions[stage.ID+"/agent"] = typesafe.Choice{
				Instructions: named(map[string]any{
					"question": "Which agent should do this stage of the task?",
					"consider": []string{
						"the stage's own work, from its title and what the task asks of it",
						"an agent that specializes in this kind of work over a general-purpose one",
					},
				}),
				Options: options,
			}
		}
	}
	levels := make([]any, len(JevLevels))
	for index, level := range JevLevels {
		levels[index] = level
	}
	questions[stage.ID+"/score"] = typesafe.Score{
		Instructions: named(map[string]any{
			"question": "How hard is this stage's own work?",
			"note":     "Score the stage's work, not the whole task: a stage that only profiles, summarizes, or writes a short note is easy even in a large task, while a stage that plans or implements the task is as hard as the task.",
		}),
		Levels: levels,
	}
	for _, skill := range jevExtras(stage, request.Skills) {
		questions[stage.ID+"/skill/"+skill.ID] = typesafe.Noul{
			Instructions: named(map[string]any{
				"statement": "The agent doing this stage needs this skill: its instructions cover what the stage's work touches.",
				"skill":     map[string]string{"id": skill.ID, "description": skill.Description},
			}),
			True:  "The stage's work touches what the skill covers.",
			False: "The stage's work does not touch what the skill covers.",
		}
	}
	return questions
}

// jevOption describes an agent as structured data, which Jev reads better
// than prose.
func jevOption(brief AgentBrief) typesafe.Option {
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

// jevExtras are the skills Jev is asked about for an auto stage: those
// offered beyond the stage's required ones. A stage a rule staffed keeps
// its own skills, so it is asked about none.
func jevExtras(stage StageBrief, offered []SkillBrief) []SkillBrief {
	if stage.Agent != "" {
		return nil
	}
	extras := make([]SkillBrief, 0, len(offered))
	for _, skill := range offered {
		if !slices.Contains(stage.Skills, skill.ID) {
			extras = append(extras, skill)
		}
	}
	return extras
}

// Staff asks Jev to staff and score every stage of the request in one call,
// and sorts the stages into those it is sure about and those for the LLM.
// Every assignment it returns has passed Validate; one that does not is
// escalated without a pick. The call is returned even when Staff fails.
func (jev Jev) Staff(ctx context.Context, request Request, registry agent.Registry, available map[string]bool) (JevStaffing, JevCall, error) {
	if jev.Client == nil {
		return JevStaffing{}, JevCall{}, errors.New("jev client is not configured")
	}
	asked := JevRequest(request, registry, jev.model())
	call := JevCall{Model: asked.Model, Confidence: domain.ConfidenceNone, StartedAt: clock.Or(jev.Clock).Now()}
	call.Sections = []domain.PromptSection{{Section: "state", Bytes: compactBytes(asked.State)}, {Section: "questions", Bytes: compactBytes(asked.Questions)}}
	response, err := jev.Client.Evaluate(ctx, asked)
	call.FinishedAt = clock.Or(jev.Clock).Now()
	if err != nil {
		call.Outcome = domain.OutcomeFailed
		if errors.Is(err, context.DeadlineExceeded) {
			call.Outcome = domain.OutcomeTimedOut
		} else if errors.Is(err, context.Canceled) {
			call.Outcome = domain.OutcomeCancelled
		}
		call.Err = err
		return JevStaffing{}, call, err
	}
	call.Outcome, call.Usage, call.Confidence = domain.OutcomeCompleted, domain.Usage{InputTokens: response.Usage.InputTokens, OutputTokens: response.Usage.OutputTokens}, domain.ConfidenceExact
	if response.Model != "" {
		call.Model = response.Model
	}
	staffing := JevStaffing{}
	for _, stage := range request.Stages {
		assignment, asked, confidence, err := jevAssignment(stage, request, registry, response.Answers)
		if err != nil {
			staffing.Unsure = append(staffing.Unsure, Escalation{Stage: stage, Reason: err.Error()})
			continue
		}
		valid, err := Validate(Decision{Assignments: []Assignment{assignment}}, []StageBrief{stage}, registry, available)
		if err != nil {
			staffing.Unsure = append(staffing.Unsure, Escalation{Stage: stage, Reason: "Go rejected Jev's answer: " + err.Error()})
			continue
		}
		pick := valid.Assignments[0]
		if pick.Jev != nil {
			pick.Jev.Model = call.Model
		}
		if asked && confidence < jev.MinConfidence {
			pick.Jev.Unsure = true
			staffing.Unsure = append(staffing.Unsure, Escalation{
				Stage: stage, Pick: &pick,
				Reason: fmt.Sprintf("Jev's confidence in %s was %.2f, under %.2f", pick.Agent, confidence, jev.MinConfidence),
			})
			continue
		}
		staffing.Sure = append(staffing.Sure, pick)
	}
	return staffing, call, nil
}

// compactBytes is a value's size as the client sends it: compact JSON, not
// the indented JSON a model prompt is measured in.
func compactBytes(value any) int {
	encoded, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// jevAssignment turns Jev's answers about a stage into an assignment, with a
// rationale written from the numbers. asked reports whether Jev chose the
// agent, and confidence how sure it was.
func jevAssignment(stage StageBrief, request Request, registry agent.Registry, answers map[string]typesafe.Answer) (assignment Assignment, asked bool, confidence float64, err error) {
	score, ok := answers[stage.ID+"/score"]
	if !ok {
		return Assignment{}, false, 0, errors.New("Jev did not score the stage")
	}
	step := JevStepScore(score.Score)
	assignment = Assignment{
		StageID: stage.ID, Skills: append([]string(nil), stage.Skills...),
		Complexity: domain.ComplexityAssessment{
			Score:     step,
			Rationale: fmt.Sprintf("Jev scored the stage's own work %d (level %.1f of 0 to 9, confidence %.2f): %s", step, score.Score, score.Confidence, JevLevels[step-1]),
		},
	}
	if stage.Agent != "" {
		assignment.Agent, assignment.Rationale = stage.Agent, "the rule names "+stage.Agent
		return assignment, false, 1, nil
	}
	assignment.StaffedBy, assignment.Jev = domain.StaffedByJev, &domain.JevPick{}
	if choice, ok := answers[stage.ID+"/agent"]; ok {
		*assignment.Jev = jevPick(choice)
		assignment.Agent, assignment.Rationale = choice.Choice, jevChoiceRationale(*assignment.Jev)
		asked, confidence = true, choice.Confidence
	} else {
		candidates := JevCandidates(stage, request.Agents, registry)
		if len(candidates) != 1 {
			return Assignment{}, false, 0, errors.New("no agent Jev may choose can serve the stage")
		}
		assignment.Agent, confidence = candidates[0].Name, 1
		assignment.Rationale = candidates[0].Name + " is the only agent that can serve the stage"
	}
	assignment.Jev.Agent, assignment.Jev.ComplexityConfidence = assignment.Agent, score.Confidence
	for _, skill := range jevExtras(stage, request.Skills) {
		if answer, ok := answers[stage.ID+"/skill/"+skill.ID]; ok && answer.Noul >= JevSkillThreshold {
			assignment.Skills = append(assignment.Skills, skill.ID)
		}
	}
	return assignment, asked, confidence, nil
}

// jevPick is Jev's choice of an agent: how likely and how sure it was, and
// the next most likely agent.
func jevPick(choice typesafe.Answer) domain.JevPick {
	pick := domain.JevPick{Agent: choice.Choice, Probability: choice.Confidence, Confidence: choice.Confidence}
	if probability, ok := choice.Probabilities[choice.Choice]; ok {
		pick.Probability = probability
	}
	for name, probability := range choice.Probabilities {
		if name == choice.Choice {
			continue
		}
		// Equally likely agents go by name, so the same answer always reads
		// the same.
		if pick.RunnerUp == "" || probability > pick.RunnerUpProbability || (probability == pick.RunnerUpProbability && name < pick.RunnerUp) {
			pick.RunnerUp, pick.RunnerUpProbability = name, probability
		}
	}
	return pick
}

// jevChoiceRationale says what Jev chose and how sure it was, for example
// "Jev chose implementer (p 0.91; next: reviewer, 0.05)".
func jevChoiceRationale(pick domain.JevPick) string {
	if pick.RunnerUp == "" {
		return fmt.Sprintf("Jev chose %s (p %.2f)", pick.Agent, pick.Probability)
	}
	return fmt.Sprintf("Jev chose %s (p %.2f; next: %s, %.2f)", pick.Agent, pick.Probability, pick.RunnerUp, pick.RunnerUpProbability)
}
