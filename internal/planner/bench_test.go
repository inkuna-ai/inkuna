package planner

import (
	"context"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// BenchmarkPlanEveryOwnFlow plans every flow in Inkuna's own
// .inkuna/rules.yaml for each task kind it matches, with deterministic
// staffing, as a task's planning does once its rules are read. Planning
// draws nothing at random, so its input is the repository's own rules.
func BenchmarkPlanEveryOwnFlow(b *testing.B) {
	own := ownPlanning(b)
	names := make([]string, 0, len(own.flows))
	for name := range own.flows {
		names = append(names, name)
	}
	// Map order would vary the work between runs.
	slices.Sort(names)
	task := testTask(domain.TaskImplementation)
	b.ReportAllocs()
	for b.Loop() {
		for _, name := range names {
			for _, kind := range own.kinds[name] {
				task.Kind = kind
				if _, err := Build(context.Background(), Input{
					Task: task, Skills: own.packages, Rules: own.document, Registry: own.registry,
					DefaultRuntime: domain.RuntimeClaude, Disabled: true, RuleName: name,
				}); err != nil {
					b.Fatalf("rule %s (%s): %v", name, kind, err)
				}
			}
		}
	}
}
