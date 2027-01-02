package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// TestGrokLive runs one small step through the real grok, so a release that
// changes a flag, an event, or a permission rule Inkuna relies on is found
// before a user finds it. It costs a few thousand tokens of the cheapest
// model. grok must be on PATH, or named by INKUNA_GROK_BINARY, and signed in;
// XAI_API_KEY is passed on, as a declared secret is, for a machine that signs
// in with a key (docs/configuration.md).
func TestGrokLive(t *testing.T) {
	if os.Getenv("INKUNA_GROK_LIVE") != "1" {
		t.Skip("set INKUNA_GROK_LIVE=1 to run a step through the real Grok Build CLI")
	}
	t.Parallel()
	work, state := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "note.txt"), []byte("The word is plum.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := RunRequest{
		RunID: "live", WorkingDir: work, Permission: domain.PermissionWorktree, Model: "grok-4.5", ReasoningEffort: "low",
		Prompt: []byte("Read note.txt. Create copy.txt in the same directory holding only the word it names, then report that word."),
		Schema: []byte(`{"type":"object","properties":{"word":{"type":"string"}},"required":["word"],"additionalProperties":false}`),
		Budget: domain.Budget{WallTimeSeconds: 180, MaxOutputBytes: 1 << 20}, Resumable: true, StateDir: state,
	}
	if key := os.Getenv("XAI_API_KEY"); key != "" {
		request.Environment = []string{"XAI_API_KEY=" + key}
	}
	grok := NewGrok(os.Getenv("INKUNA_GROK_BINARY"))
	result, err := grok.Start(t.Context(), request, func(event domain.RunEvent) error {
		t.Logf("%s: %s", event.Kind, event.Summary)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var output struct{ Word string }
	if err := json.Unmarshal(result.Output, &output); err != nil || !strings.EqualFold(output.Word, "plum") {
		t.Fatalf("output = %s (%v), want the word plum", result.Output, err)
	}
	if copied, err := os.ReadFile(filepath.Join(work, "copy.txt")); err != nil || !strings.EqualFold(strings.TrimSpace(string(copied)), "plum") {
		t.Fatalf("copy.txt = %q, %v", copied, err)
	}
	if len(result.Denials) != 0 || result.Refused {
		t.Fatalf("the step was refused %+v", result.Denials)
	}
	// Costs, routing, and the next turn are read from these.
	if result.Session == "" || !strings.Contains(result.Model, "grok-4.5") || result.Usage.TotalInputTokens() == 0 || result.Usage.OutputTokens == 0 {
		t.Fatalf("session %q, model %q, usage %+v", result.Session, result.Model, result.Usage)
	}
}
