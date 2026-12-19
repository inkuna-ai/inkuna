package orchestrator_test

// The Jev staffing eval (#25, docs/jev.md). Neither live test runs in task ci:
//
//	INKUNA_JEV_LLM=claude go test ./internal/orchestrator -run TestJevRecordLLM -timeout 60m
//
// staffs every fixture with the LLM orchestrator on Claude Code, as planning
// would, and records its decisions in testdata/jev/llm-claude.json, so the
// eval compares against a fixed record instead of calling Claude every time.
//
//	INKUNA_JEV_LIVE=1 go test ./internal/orchestrator -run TestJevEval -timeout 30m
//
// asks Jev about every fixture in each state shape, INKUNA_JEV_REPEATS times
// (3 by default), and prints the report docs/jev.md quotes. It also writes
// the report and every answer under .inkuna/out/. The key is
// TYPESAFE_API_KEY, from the environment or the keychain.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

const (
	jevLLMRecordFile = "llm-claude.json"
	// jevPricePerMillion is TypeSafe's reported price in US dollars per
	// million input tokens; output is free. TypeSafe publishes no pricing
	// page, so docs/jev.md says where the figure comes from.
	jevPricePerMillion = 0.042
)

// jevLLMRun is the LLM orchestrator's staffing of one fixture.
type jevLLMRun struct {
	Decision   orchestrator.Decision `json:"decision"`
	Error      string                `json:"error,omitempty"`
	Usage      domain.Usage          `json:"usage"`
	Model      string                `json:"model,omitempty"`
	WallMillis int64                 `json:"wallMillis"`
}

type jevLLMRecord struct {
	Runtime         domain.Runtime       `json:"runtime"`
	Model           string               `json:"model,omitempty"`
	ReasoningEffort string               `json:"reasoningEffort,omitempty"`
	RecordedAt      string               `json:"recordedAt"`
	Runs            map[string]jevLLMRun `json:"runs"`
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func TestJevRecordLLM(t *testing.T) {
	if os.Getenv("INKUNA_JEV_LLM") != "claude" {
		t.Skip("set INKUNA_JEV_LLM=claude to record the LLM orchestrator's staffing of the Jev fixtures")
	}
	var instructions string
	for _, definition := range agent.BuiltIn() {
		if definition.Name == agent.Orchestrator {
			instructions = definition.Instructions
		}
	}
	remote := orchestrator.RuntimeRemote{Runtime: agentruntime.NewClaude(envOr("INKUNA_JEV_LLM_BINARY", "claude"))}
	record := jevLLMRecord{
		Runtime: domain.RuntimeClaude, Model: os.Getenv("INKUNA_JEV_LLM_MODEL"), ReasoningEffort: envOr("INKUNA_JEV_LLM_EFFORT", "high"),
		RecordedAt: time.Now().UTC().Format(time.RFC3339), Runs: map[string]jevLLMRun{},
	}
	fixtures := loadJevFixtures(t)
	var mu sync.Mutex
	var group sync.WaitGroup
	slots := make(chan struct{}, 3)
	for _, fixture := range fixtures {
		group.Add(1)
		go func() {
			defer group.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			// As planning runs it: no tools, in an empty directory, with the
			// built-in orchestrator's instructions.
			options := orchestrator.Options{
				Runtime: domain.RuntimeClaude, Model: record.Model, ReasoningEffort: record.ReasoningEffort, WallTimeSeconds: 600,
				WorkingDir: t.TempDir(), RunID: "jev-eval-" + fixture.Name, Instructions: instructions,
			}
			started := time.Now()
			raw, call, err := remote.Decide(context.Background(), fixture.Request, options, nil)
			run := jevLLMRun{Usage: call.Usage, Model: call.ModelUsed, WallMillis: time.Since(started).Milliseconds()}
			if err != nil {
				run.Error = err.Error()
			} else if validated, err := orchestrator.Validate(raw, fixture.Request.Stages, fixture.registry(), fixture.available()); err != nil {
				run.Error = "rejected: " + err.Error()
			} else {
				run.Decision = validated
			}
			mu.Lock()
			record.Runs[fixture.Name] = run
			mu.Unlock()
			t.Logf("%s: %d ms, error %q", fixture.Name, run.WallMillis, run.Error)
		}()
	}
	group.Wait()
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jevFixtureDir, jevLLMRecordFile), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func loadJevLLMRecord(t *testing.T) *jevLLMRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(jevFixtureDir, jevLLMRecordFile))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var record jevLLMRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return &record
}

// jevRuns are one shape's answers: for each fixture, one per repeat.
type jevRuns map[string][]jevPlanAnswer

func TestJevEval(t *testing.T) {
	if os.Getenv("INKUNA_JEV_LIVE") != "1" {
		t.Skip("set INKUNA_JEV_LIVE=1 to run the Jev eval against TypeSafe's API")
	}
	key, _, err := secrets.NewResolver(secrets.Keyring{}).Resolve(typesafe.EnvAPIKey)
	if err != nil || strings.TrimSpace(key) == "" {
		t.Fatalf("the Jev eval needs %s in the environment or the keychain", typesafe.EnvAPIKey)
	}
	client, err := typesafe.New(key, &http.Client{})
	if err != nil {
		t.Fatal(err)
	}
	model := envOr("INKUNA_JEV_MODEL", typesafe.DefaultModel)
	repeats, err := strconv.Atoi(envOr("INKUNA_JEV_REPEATS", "3"))
	if err != nil || repeats < 1 {
		t.Fatalf("INKUNA_JEV_REPEATS must be a positive number")
	}
	fixtures := loadJevFixtures(t)
	// One request at a time, so each plan's wall time is what planning
	// would wait, not a share of a busy connection.
	runs := map[jevShape]jevRuns{}
	for _, shape := range jevShapes {
		runs[shape] = jevRuns{}
		for repeat := 0; repeat < repeats; repeat++ {
			for _, fixture := range fixtures {
				plan, err := askJev(context.Background(), client, fixture, shape, model)
				if err != nil {
					t.Fatal(err)
				}
				runs[shape][fixture.Name] = append(runs[shape][fixture.Name], plan)
			}
		}
	}
	report := jevReport(fixtures, runs, loadJevLLMRecord(t), model, repeats)
	fmt.Println(report)
	out := filepath.Join("..", "..", ".inkuna", "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	answers, err := json.MarshalIndent(runs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{"jev-eval.md": []byte(report), "jev-answers.json": answers} {
		if err := os.WriteFile(filepath.Join(out, name), contents, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestJevQuestionsOffline runs in task ci: every fixture's questions, in
// both shapes, pass the client's checks and limits and come back as answers,
// from a fake server that answers anything.
func TestJevQuestionsOffline(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body struct {
			Model     string `json:"model"`
			Questions map[string]struct {
				Type     typesafe.Type   `json:"type"`
				Criteria json.RawMessage `json:"criteria"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		answers := map[string]any{}
		for name, question := range body.Questions {
			switch question.Type {
			case typesafe.TypeChoice:
				var options map[string]any
				_ = json.Unmarshal(question.Criteria, &options)
				names := make([]string, 0, len(options))
				for option := range options {
					names = append(names, option)
				}
				sort.Strings(names)
				answers[name] = map[string]any{"type": "choice", "choice": names[0], "confidence": 0.9, "probabilities": map[string]float64{names[0]: 0.9}}
			case typesafe.TypeScore:
				answers[name] = map[string]any{"type": "score", "score": 3.4, "confidence": 0.8, "probabilities": map[string]float64{"3": 0.6, "4": 0.4}}
			case typesafe.TypeNoul:
				answers[name] = map[string]any{"type": "noul", "noul": 0.7}
			}
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"model": body.Model, "answers": answers, "usage": map[string]int{"input_tokens": 100}})
	}))
	defer server.Close()
	client, err := typesafe.NewWithBaseURL("test-key", server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range loadJevFixtures(t) {
		for _, shape := range jevShapes {
			plan, err := askJev(context.Background(), client, fixture, shape, typesafe.DefaultModel)
			if err != nil {
				t.Fatal(err)
			}
			for _, stage := range fixture.Request.Stages {
				answer := plan.Stages[stage.ID]
				if answer.Agent == "" || answer.Score != 4 || answer.ModeScore != 4 {
					t.Errorf("%s %s stage %q: answer %+v", fixture.Name, shape, stage.ID, answer)
				}
			}
			if shape == jevPerPlan && plan.Requests != 1 || shape == jevPerStage && plan.Requests != len(fixture.Request.Stages) {
				t.Errorf("%s %s: %d requests", fixture.Name, shape, plan.Requests)
			}
		}
	}
}

// ---- The report ----

type jevStageRef struct {
	fixture jevFixture
	stage   orchestrator.StageBrief
	label   jevLabel
}

func (ref jevStageRef) choice() bool { return len(ref.fixture.eligible(ref.stage)) > 1 }

func jevStages(fixtures []jevFixture) []jevStageRef {
	refs := make([]jevStageRef, 0)
	for _, fixture := range fixtures {
		for _, stage := range fixture.Request.Stages {
			refs = append(refs, jevStageRef{fixture, stage, fixture.Labels[stage.ID]})
		}
	}
	return refs
}

func pct(part, whole int) string {
	if whole == 0 {
		return "–"
	}
	return fmt.Sprintf("%d/%d (%.0f%%)", part, whole, 100*float64(part)/float64(whole))
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	ordered := append([]float64(nil), values...)
	sort.Float64s(ordered)
	return ordered[max(int(math.Ceil(p*float64(len(ordered))))-1, 0)]
}

func abs(value int) int { return max(value, -value) }

func assignmentOf(decision orchestrator.Decision, stageID string) (orchestrator.Assignment, bool) {
	for _, assignment := range decision.Assignments {
		if assignment.StageID == stageID {
			return assignment, true
		}
	}
	return orchestrator.Assignment{}, false
}

func jevReport(fixtures []jevFixture, runs map[jevShape]jevRuns, llm *jevLLMRecord, model string, repeats int) string {
	var out strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	stages := jevStages(fixtures)
	fallbacks := map[string]orchestrator.Decision{}
	for _, fixture := range fixtures {
		decision, err := orchestrator.Fallback(fixture.task(), fixture.Request.Stages, fixture.registry(), fixture.available())
		if err != nil {
			panic(fmt.Sprintf("%s: fallback: %v", fixture.Name, err))
		}
		fallbacks[fixture.Name] = decision
	}
	llmDecision := func(ref jevStageRef) (orchestrator.Assignment, bool) {
		if llm == nil {
			return orchestrator.Assignment{}, false
		}
		run, ok := llm.Runs[ref.fixture.Name]
		if !ok || run.Error != "" {
			return orchestrator.Assignment{}, false
		}
		return assignmentOf(run.Decision, ref.stage.ID)
	}
	answered := ""
	for _, plans := range runs[jevPerPlan] {
		answered = plans[0].Model
		break
	}
	choiceStages := 0
	for _, ref := range stages {
		if ref.choice() {
			choiceStages++
		}
	}
	w("# Jev staffing eval")
	w("")
	w("Model asked %s, answered by %s. %d fixtures, %d agent stages, %d with a choice of agent. Each shape asked %d times.", model, answered, len(fixtures), len(stages), choiceStages, repeats)
	if llm != nil {
		w("LLM orchestrator: %s, model %q, effort %q, recorded %s.", llm.Runtime, llm.Model, llm.ReasoningEffort, llm.RecordedAt)
	}

	// Agent choice, on the stages with more than one eligible agent.
	w("")
	w("## Agent choice")
	w("")
	w("Stages with a choice of agent. Jev's picks count every repeat.")
	w("")
	w("| Staffed by | Matches the label | Agrees with the LLM | Right where fallback is wrong | Wrong where fallback is right |")
	w("|---|---|---|---|---|")
	for _, shape := range jevShapes {
		var right, total, agree, agreeTotal, beats, loses int
		for _, ref := range stages {
			if !ref.choice() {
				continue
			}
			fallback, _ := assignmentOf(fallbacks[ref.fixture.Name], ref.stage.ID)
			llmPick, haveLLM := llmDecision(ref)
			for _, plan := range runs[shape][ref.fixture.Name] {
				pick := plan.Stages[ref.stage.ID].Agent
				total++
				if pick == ref.label.Agent {
					right++
					if fallback.Agent != ref.label.Agent {
						beats++
					}
				} else if fallback.Agent == ref.label.Agent {
					loses++
				}
				if haveLLM {
					agreeTotal++
					if pick == llmPick.Agent {
						agree++
					}
				}
			}
		}
		w("| Jev, %s | %s | %s | %d | %d |", shape, pct(right, total), pct(agree, agreeTotal), beats, loses)
	}
	{
		var right, total, beats, loses, fbRight int
		for _, ref := range stages {
			if !ref.choice() {
				continue
			}
			fallback, _ := assignmentOf(fallbacks[ref.fixture.Name], ref.stage.ID)
			if fallback.Agent == ref.label.Agent {
				fbRight++
			}
			if pick, ok := llmDecision(ref); ok {
				total++
				if pick.Agent == ref.label.Agent {
					right++
					if fallback.Agent != ref.label.Agent {
						beats++
					}
				} else if fallback.Agent == ref.label.Agent {
					loses++
				}
			}
		}
		if llm != nil {
			w("| LLM orchestrator | %s | – | %d | %d |", pct(right, total), beats, loses)
		}
		w("| orchestrator.Fallback | %s | – | – | – |", pct(fbRight, choiceStages))
	}

	// Complexity.
	w("")
	w("## Complexity")
	w("")
	w("Every agent stage. Jev's mean level maps to a step score as round(level)+1; the mode is the most probable level +1. Range is the widest spread of one stage's step scores across repeats.")
	w("")
	w("| Scored by | Mean distance from the label | Within 1 | Mean distance, mode | Mean distance from the LLM | Stages whose score moved between repeats | Mean range |")
	w("|---|---|---|---|---|---|---|")
	for _, shape := range jevShapes {
		var dist, modeDist, llmDist, ranges []float64
		within, total, moved := 0, 0, 0
		for _, ref := range stages {
			low, high := 11, 0
			llmPick, haveLLM := llmDecision(ref)
			for _, plan := range runs[shape][ref.fixture.Name] {
				answer := plan.Stages[ref.stage.ID]
				d := abs(answer.Score - ref.label.Score)
				dist = append(dist, float64(d))
				modeDist = append(modeDist, float64(abs(answer.ModeScore-ref.label.Score)))
				if haveLLM {
					llmDist = append(llmDist, float64(abs(answer.Score-llmPick.Complexity.Score)))
				}
				total++
				if d <= 1 {
					within++
				}
				low, high = min(low, answer.Score), max(high, answer.Score)
			}
			if high > low {
				moved++
			}
			ranges = append(ranges, float64(high-low))
		}
		llmCell := "–"
		if len(llmDist) > 0 {
			llmCell = fmt.Sprintf("%.2f", mean(llmDist))
		}
		w("| Jev, %s | %.2f | %s | %.2f | %s | %s | %.2f |", shape, mean(dist), pct(within, total), mean(modeDist), llmCell, pct(moved, len(stages)), mean(ranges))
	}
	{
		var llmDist, fbDist []float64
		llmWithin, fbWithin := 0, 0
		for _, ref := range stages {
			if pick, ok := llmDecision(ref); ok {
				d := abs(pick.Complexity.Score - ref.label.Score)
				llmDist = append(llmDist, float64(d))
				if d <= 1 {
					llmWithin++
				}
			}
			fallback, _ := assignmentOf(fallbacks[ref.fixture.Name], ref.stage.ID)
			d := abs(fallback.Complexity.Score - ref.label.Score)
			fbDist = append(fbDist, float64(d))
			if d <= 1 {
				fbWithin++
			}
		}
		if llm != nil {
			w("| LLM orchestrator | %.2f | %s | – | – | – | – |", mean(llmDist), pct(llmWithin, len(llmDist)))
		}
		w("| orchestrator.AssessStage | %.2f | %s | – | – | – | – |", mean(fbDist), pct(fbWithin, len(fbDist)))
	}

	// Skills, on auto stages that have extras to choose from.
	w("")
	w("## Skills")
	w("")
	w("Auto stages with skills offered beyond their required ones, with the agent Jev chose. \"ask\" takes every extra Jev rates at or over the threshold; \"declared\" keeps the chosen agent's declared skills and asks about the rest.")
	w("")
	w("| Shape | Strategy | Threshold | Whole set matches the label | Extras given that the label has | Extras the label has that were given |")
	w("|---|---|---|---|---|---|")
	for _, shape := range jevShapes {
		for _, strategy := range []string{"ask", "declared"} {
			for _, threshold := range []float64{0.3, 0.5, 0.7} {
				exact, total, given, givenRight, wanted, wantedGiven := 0, 0, 0, 0, 0, 0
				for _, ref := range stages {
					if len(extras(ref.fixture, ref.stage)) == 0 {
						continue
					}
					for _, plan := range runs[shape][ref.fixture.Name] {
						skills := jevSkills(ref.fixture, ref.stage, plan.Stages[ref.stage.ID], strategy, threshold)
						total++
						if slices.Equal(skills, sorted(ref.label.Skills)) {
							exact++
						}
						for _, brief := range extras(ref.fixture, ref.stage) {
							has, want := slices.Contains(skills, brief.ID), slices.Contains(ref.label.Skills, brief.ID)
							if has {
								given++
								if want {
									givenRight++
								}
							}
							if want {
								wanted++
								if has {
									wantedGiven++
								}
							}
						}
					}
				}
				w("| %s | %s | %.1f | %s | %s | %s |", shape, strategy, threshold, pct(exact, total), pct(givenRight, given), pct(wantedGiven, wanted))
			}
		}
	}
	if llm != nil {
		exact, total := 0, 0
		for _, ref := range stages {
			if len(extras(ref.fixture, ref.stage)) == 0 {
				continue
			}
			if pick, ok := llmDecision(ref); ok {
				total++
				if slices.Equal(sorted(pick.Skills), sorted(ref.label.Skills)) {
					exact++
				}
			}
		}
		w("")
		w("The LLM orchestrator's whole set matches the label on %s.", pct(exact, total))
	}

	// Confidence floors.
	for _, shape := range jevShapes {
		w("")
		w("## Confidence floor, %s", shape)
		w("")
		w("An agent answer under the floor escalates its stage. Of the rest, how many picks were wrong; and, of the escalated, how often Jev's pick and the fallback's were right.")
		w("")
		w("| Agent floor | Escalated | Wrong among confident | Jev right among escalated | Fallback right among escalated |")
		w("|---|---|---|---|---|")
		for _, floor := range []float64{0.5, 0.6, 0.7, 0.8, 0.85, 0.9, 0.95} {
			escalated, total, confident, wrong, jevRight, fbRight := 0, 0, 0, 0, 0, 0
			for _, ref := range stages {
				if !ref.choice() {
					continue
				}
				fallback, _ := assignmentOf(fallbacks[ref.fixture.Name], ref.stage.ID)
				for _, plan := range runs[shape][ref.fixture.Name] {
					answer := plan.Stages[ref.stage.ID]
					total++
					if answer.AgentConfidence < floor {
						escalated++
						if answer.Agent == ref.label.Agent {
							jevRight++
						}
						if fallback.Agent == ref.label.Agent {
							fbRight++
						}
						continue
					}
					confident++
					if answer.Agent != ref.label.Agent {
						wrong++
					}
				}
			}
			w("| %.2f | %s | %s | %s | %s |", floor, pct(escalated, total), pct(wrong, confident), pct(jevRight, escalated), pct(fbRight, escalated))
		}
		w("")
		w("| Score floor | Escalated | Off by more than 1 among confident |")
		w("|---|---|---|")
		for _, floor := range []float64{0.3, 0.4, 0.5, 0.6, 0.7, 0.8} {
			escalated, total, confident, off := 0, 0, 0, 0
			for _, ref := range stages {
				for _, plan := range runs[shape][ref.fixture.Name] {
					answer := plan.Stages[ref.stage.ID]
					total++
					if answer.ScoreConfidence < floor {
						escalated++
						continue
					}
					confident++
					if abs(answer.Score-ref.label.Score) > 1 {
						off++
					}
				}
			}
			w("| %.2f | %s | %s |", floor, pct(escalated, total), pct(off, confident))
		}
		var agentConf, scoreConf []float64
		for _, ref := range stages {
			for _, plan := range runs[shape][ref.fixture.Name] {
				answer := plan.Stages[ref.stage.ID]
				if ref.choice() {
					agentConf = append(agentConf, answer.AgentConfidence)
				}
				scoreConf = append(scoreConf, answer.ScoreConfidence)
			}
		}
		w("")
		w("Agent confidence: median %.2f, 10th percentile %.2f. Score confidence: median %.2f, 10th percentile %.2f.", percentile(agentConf, 0.5), percentile(agentConf, 0.1), percentile(scoreConf, 0.5), percentile(scoreConf, 0.1))
	}

	// Cost and latency.
	w("")
	w("## Cost and latency per plan")
	w("")
	w("Jev at $%.3f per million input tokens, output free. Wall time is one plan's requests one after another.", jevPricePerMillion)
	w("")
	w("| Staffed by | Requests | Input tokens | Output tokens | Cost | Mean wall | 90th percentile wall | Failed |")
	w("|---|---|---|---|---|---|---|---|")
	perToken := map[jevShape][]float64{}
	for _, shape := range jevShapes {
		var requests, tokens, walls []float64
		for _, plans := range runs[shape] {
			for _, plan := range plans {
				requests = append(requests, float64(plan.Requests))
				tokens = append(tokens, float64(plan.InputTokens))
				walls = append(walls, plan.Wall.Seconds())
				if plan.InputTokens > 0 {
					perToken[shape] = append(perToken[shape], float64(plan.RequestBytes)/float64(plan.InputTokens))
				}
			}
		}
		w("| Jev, %s | %.1f | %.0f | 0 | $%.6f | %.2f s | %.2f s | 0 |", shape, mean(requests), mean(tokens), mean(tokens)*jevPricePerMillion/1e6, mean(walls), percentile(walls, 0.9))
	}
	if llm != nil {
		var tokens, output, cents, walls []float64
		failed := 0
		for _, run := range llm.Runs {
			if run.Error != "" {
				failed++
			}
			tokens = append(tokens, float64(run.Usage.TotalInputTokens()))
			output = append(output, float64(run.Usage.OutputTokens))
			cents = append(cents, domain.CentsOf(run.Usage.ReportedMicros))
			walls = append(walls, float64(run.WallMillis)/1000)
		}
		w("| LLM orchestrator | 1 | %.0f | %.0f | $%.4f (reported) | %.2f s | %.2f s | %d |", mean(tokens), mean(output), mean(cents)/100, mean(walls), percentile(walls, 0.9), failed)
	}
	w("")
	for _, shape := range jevShapes {
		w("Jev, %s: %.2f bytes of state and questions per billed input token (lowest %.2f).", shape, mean(perToken[shape]), percentile(perToken[shape], 0))
	}

	// Every stage.
	w("")
	w("## Every stage")
	w("")
	w("First repeat. Agent with its confidence, in brackets when Go chose it, then the step score.")
	w("")
	w("| Fixture / stage | Label | Jev per-plan | Jev per-stage | LLM | Fallback |")
	w("|---|---|---|---|---|---|")
	cell := func(answer jevStageAnswer) string {
		if !answer.Asked {
			return fmt.Sprintf("(%s) · %d", answer.Agent, answer.Score)
		}
		return fmt.Sprintf("%s %.2f · %d", answer.Agent, answer.AgentConfidence, answer.Score)
	}
	for _, ref := range stages {
		llmCell := "–"
		if pick, ok := llmDecision(ref); ok {
			llmCell = fmt.Sprintf("%s · %d", pick.Agent, pick.Complexity.Score)
		}
		fallback, _ := assignmentOf(fallbacks[ref.fixture.Name], ref.stage.ID)
		w("| %s / %s | %s · %d | %s | %s | %s | %s · %d |", ref.fixture.Name, ref.stage.ID, ref.label.Agent, ref.label.Score,
			cell(runs[jevPerPlan][ref.fixture.Name][0].Stages[ref.stage.ID]), cell(runs[jevPerStage][ref.fixture.Name][0].Stages[ref.stage.ID]),
			llmCell, fallback.Agent, fallback.Complexity.Score)
	}
	return out.String()
}
