package storage

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// sumTotals adds totals up field by field, as a reader summing groups would.
func sumTotals(list ...domain.CallTotals) domain.CallTotals {
	var sum domain.CallTotals
	for _, total := range list {
		sum.Usage = sum.Usage.Add(total.Usage)
		sum.Cost.ReportedMicros += total.Cost.ReportedMicros
		sum.Cost.EstimatedMicros += total.Cost.EstimatedMicros
		sum.Cost.UnknownCalls += total.Cost.UnknownCalls
		sum.BestMicros += total.BestMicros
		sum.SubscriptionMicros += total.SubscriptionMicros
		sum.Confidence.Exact += total.Confidence.Exact
		sum.Confidence.Derived += total.Confidence.Derived
		sum.Confidence.Partial += total.Confidence.Partial
		sum.Confidence.None += total.Confidence.None
		sum.Confidence.Legacy += total.Confidence.Legacy
		sum.Calls += total.Calls
		sum.DurationMs += total.DurationMs
	}
	return sum
}

func groupTotals(groups []domain.CostGroup) domain.CallTotals {
	list := make([]domain.CallTotals, 0, len(groups))
	for _, group := range groups {
		list = append(list, group.Total)
	}
	return sumTotals(list...)
}

// sameTotals compares totals by the reasoning they add up to, not where it
// is kept.
func sameTotals(left, right domain.CallTotals) bool {
	if !sameFigures(left.Usage, right.Usage) {
		return false
	}
	left.Usage, right.Usage = domain.Usage{}, domain.Usage{}
	return left == right
}

// randomCall is a call of a seeded mix: any kind of call in any run of the
// task or in its planning, by any agent on any runtime and model, priced
// from any source, at any confidence, and signed in either way.
func randomCall(random *rand.Rand, task string, runs []string, index int, at time.Time) domain.UsageRecord {
	pick := func(values ...string) string { return values[random.IntN(len(values))] }
	record := domain.UsageRecord{
		TaskID: task, StepID: pick("research", "implement", "review", "document"), CallID: fmt.Sprintf("%s-call-%d", task, index), Turn: 1 + random.IntN(3),
		Kind: domain.CallWorker, Agent: pick("researcher", "implementer", "reviewer"), Runtime: domain.Runtime(pick("claude", "codex", "copilot")),
		Model: pick("claude-haiku-5-5", "gpt-5.6-luna", "", "claude-opus-5-5"), AuthMode: pick(domain.AuthSubscription, domain.AuthAPIKey, ""),
		Usage: domain.Usage{
			InputTokens: random.IntN(5000), CacheWriteTokens: random.IntN(30000), CacheReadTokens: random.IntN(200000), OutputTokens: random.IntN(9000),
			PremiumMilli: int64(random.IntN(3)) * 330, Turns: random.IntN(5),
		},
		Outcome:    pick(domain.OutcomeCompleted, domain.OutcomeFailed, domain.OutcomeTimedOut, domain.OutcomeCancelled, domain.OutcomeInterrupted),
		Confidence: pick(domain.ConfidenceExact, domain.ConfidenceDerived, domain.ConfidencePartial, domain.ConfidenceNone, domain.ConfidenceLegacy),
		StartedAt:  at.Add(-time.Duration(random.IntN(600_000)) * time.Millisecond), FinishedAt: at,
		CallKey: fmt.Sprintf("%s-call-%d@start", task, index),
	}
	if random.IntN(3) == 0 {
		reasoning := random.IntN(record.Usage.OutputTokens + 1)
		record.Usage.ReasoningTokens = &reasoning
	}
	switch run := random.IntN(len(runs) + 1); run {
	case len(runs):
		record.Kind, record.Agent, record.StepID = domain.CallOrchestrator, "orchestrator", pick("staffing", "title", "branching")
	default:
		record.ExecutionID = runs[run]
		if random.IntN(4) == 0 {
			record.Kind = domain.CallPeer
		}
	}
	// A cost of any size down to a single millionth of a dollar, which a
	// float sum would lose.
	micros := 1 + random.Int64N(5_000_000)
	switch pick(domain.CostReported, domain.CostEstimated, domain.CostUnknown) {
	case domain.CostReported:
		record.Cost = domain.Cost{Micros: micros, Source: domain.CostReported, EstimatedMicros: micros + random.Int64N(100), PricingVersion: 1}
		record.Usage.ReportedMicros = micros
	case domain.CostEstimated:
		record.Cost = domain.Cost{Micros: micros, Source: domain.CostEstimated, EstimatedMicros: micros, PricingVersion: 1}
	default:
		record.Cost = domain.Cost{Source: domain.CostUnknown}
	}
	return record
}

func TestEveryGroupingOfStoredCallsAddsUpExactly(t *testing.T) {
	t.Parallel()
	store := historyStore(t)
	tasks := map[string][]string{"alpha": {"alpha-1", "alpha-2"}, "beta": {"beta-1"}}
	for task, runs := range tasks {
		fillTask(t, store, task, runs, "")
	}
	ctx := context.Background()
	random := rand.New(rand.NewPCG(28, 186))
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	for index := range 400 {
		task := "alpha"
		if index%3 == 0 {
			task = "beta"
		}
		at = at.Add(time.Duration(1+random.IntN(90)) * time.Second)
		if _, err := store.RecordUsage(ctx, randomCall(random, task, tasks[task], index, at)); err != nil {
			t.Fatal(err)
		}
	}
	var lines []domain.CallTotals
	for task := range tasks {
		cost, err := store.TaskCost(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		calls, err := store.usage(ctx, `WHERE task_id=? ORDER BY id`, task)
		if err != nil {
			t.Fatal(err)
		}
		var direct domain.CallTotals
		for _, call := range calls {
			direct = direct.Add(call)
		}
		if !sameTotals(cost.Total, direct) || cost.Total.Calls != len(calls) {
			t.Fatalf("%s: the total %+v is not its calls' sum %+v", task, cost.Total, direct)
		}
		for name, groups := range map[string][]domain.CostGroup{"agents": cost.ByAgent, "runtimes": cost.ByRuntime, "models": cost.ByModel} {
			if got := groupTotals(groups); !sameTotals(got, cost.Total) {
				t.Errorf("%s: %s add up to %+v, not the total %+v", task, name, got, cost.Total)
			}
		}
		runTotals := make([]domain.CallTotals, 0, len(cost.Runs))
		for _, run := range cost.Runs {
			steps := make([]domain.CallTotals, 0, len(run.Steps))
			for _, step := range run.Steps {
				var calls domain.CallTotals
				for _, call := range step.Calls {
					calls = calls.Add(call)
				}
				if !sameTotals(calls, step.Total) {
					t.Errorf("%s: step %s of %s is %+v, not its calls' %+v", task, step.StepID, run.ExecutionID, step.Total, calls)
				}
				steps = append(steps, step.Total)
			}
			if got := sumTotals(steps...); !sameTotals(got, run.Total) {
				t.Errorf("%s: the steps of %s add up to %+v, not its total %+v", task, run.ExecutionID, got, run.Total)
			}
			runTotals = append(runTotals, run.Total)
		}
		runs := sumTotals(runTotals...)
		if got := groupTotals(cost.ByStep); !sameTotals(got, runs) {
			t.Errorf("%s: steps add up to %+v, not the runs' %+v", task, got, runs)
		}
		if got := sumTotals(cost.Planning.Total, runs); !sameTotals(got, cost.Total) {
			t.Errorf("%s: planning and runs add up to %+v, not the total %+v", task, got, cost.Total)
		}
		if cost.Total.BestMicros != cost.Total.Cost.ReportedMicros+cost.Total.Cost.EstimatedMicros {
			t.Errorf("%s: best %d is not reported %d and estimated %d", task, cost.Total.BestMicros, cost.Total.Cost.ReportedMicros, cost.Total.Cost.EstimatedMicros)
		}
		lines = append(lines, cost.Total)
	}
	period, err := store.PeriodCost(ctx, "", time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// fillTask stored a call for each task's planning and each run too.
	if len(period.Tasks) != 2 || period.Total.Calls != 400+5 || period.Total.Confidence.Exact == 0 || period.Total.Cost.UnknownCalls == 0 {
		t.Fatalf("the period holds %d tasks and %d calls: %+v", len(period.Tasks), period.Total.Calls, period.Total)
	}
	var tasksTotal []domain.CallTotals
	for _, line := range period.Tasks {
		tasksTotal = append(tasksTotal, line.Total)
	}
	if got := sumTotals(tasksTotal...); !sameTotals(got, period.Total) || !sameTotals(period.Total, sumTotals(lines...)) {
		t.Fatalf("the period's tasks add up to %+v; its total is %+v; the tasks' own totals %+v", got, period.Total, sumTotals(lines...))
	}
}
