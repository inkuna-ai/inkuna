package prereq

import (
	"context"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func TestTheRuntimeIsTheFirstSignedInCLI(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		missing, signedOut []string
		want               domain.Runtime
		help               []string
	}{
		"all":                        {want: domain.RuntimeClaude},
		"Claude signed out":          {signedOut: []string{"claude"}, want: domain.RuntimeCodex},
		"only Codex":                 {missing: []string{"claude", "copilot", "agy", "grok"}, want: domain.RuntimeCodex},
		"Antigravity before Copilot": {missing: []string{"claude", "grok"}, signedOut: []string{"codex"}, want: domain.RuntimeAntigravity},
		"Grok before Copilot":        {missing: []string{"claude", "agy"}, signedOut: []string{"codex"}, want: domain.RuntimeGrok},
		"only Copilot":               {missing: []string{"claude", "codex", "agy", "grok"}, want: domain.RuntimeCopilot},
		"none signed in": {missing: []string{"copilot", "agy", "grok"}, signedOut: []string{"claude", "codex"},
			help: []string{"No provider CLI is signed in.", "Claude Code: sign in with claude auth login", "Codex CLI: sign in with codex login"}},
		"none installed": {missing: []string{"claude", "codex", "copilot", "agy", "grok"},
			help: []string{"No provider CLI is installed.", "Claude Code, Codex CLI, Antigravity CLI, Grok Build, or GitHub Copilot CLI"}},
	} {
		fake := everything("linux")
		for _, program := range test.missing {
			fake.programs[program] = false
		}
		for _, program := range test.signedOut {
			for _, line := range []string{"claude auth status", "codex login status"} {
				if strings.HasPrefix(line, program) {
					delete(fake.outputs, line)
					fake.failures[line] = "Not logged in"
				}
			}
		}
		report := CheckProviders(context.Background(), fake, Options{OS: "linux"})
		if got := report.Runtime(); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
		for _, want := range test.help {
			if help := report.SignInHelp(); !strings.Contains(help, want) {
				t.Errorf("%s: help %q does not say %q", name, help, want)
			}
		}
		for _, line := range fake.ran {
			if strings.HasPrefix(line, "git ") || strings.HasPrefix(line, "gh ") {
				t.Errorf("%s: ran %q, though only the provider CLIs were asked about", name, line)
			}
		}
	}
}
