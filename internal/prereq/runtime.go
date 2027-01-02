package prereq

import (
	"slices"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// runtimeOrder is the order Runtime looks in. Copilot is last because its
// CLI cannot report whether it is signed in, so any that can goes first.
var runtimeOrder = []domain.Runtime{domain.RuntimeClaude, domain.RuntimeCodex, domain.RuntimeAntigravity, domain.RuntimeGrok, domain.RuntimeCopilot}

// Runtime is the runtime a new project takes when none was chosen: the
// first provider CLI, in a fixed order, that is installed and signed in. It
// is empty when none is.
func (report Report) Runtime() domain.Runtime {
	for _, item := range report.providers() {
		if item.Status == Present {
			return domain.Runtime(item.ID)
		}
	}
	return ""
}

// SignInHelp says what to do when Runtime finds none, one step for each CLI
// that is installed.
func (report Report) SignInHelp() string {
	var steps, names []string
	for _, item := range report.providers() {
		names = append(names, item.Name)
		if item.Status == Missing {
			continue
		}
		step := item.Remedy()
		if step == "" {
			step = item.Detail
		}
		steps = append(steps, item.Name+": "+step)
	}
	if len(steps) == 0 {
		return "No provider CLI is installed. Install one and sign in to it: " + oneOf(names) + "."
	}
	return "No provider CLI is signed in. " + strings.Join(steps, "; ") + "."
}

// providers are the provider CLIs in runtimeOrder.
func (report Report) providers() []Item {
	var found []Item
	for _, name := range runtimeOrder {
		if index := slices.IndexFunc(report.Items, func(item Item) bool { return item.Group == GroupProvider && item.ID == string(name) }); index >= 0 {
			found = append(found, report.Items[index])
		}
	}
	return found
}
