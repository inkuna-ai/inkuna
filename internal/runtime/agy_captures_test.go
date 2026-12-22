package runtime

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheAgyCapturesAreWholeRuns checks the runs captured from Antigravity's
// CLI (testdata/agy, #220) stay usable as test data for its adapter: each is
// one JSON event per line, of a kind agy writes, and ends in the one result
// event that says how the run ended. A capture edited by hand, as when a
// personal path is replaced, is caught here rather than in the adapter's
// tests.
func TestTheAgyCapturesAreWholeRuns(t *testing.T) {
	t.Parallel()
	captures, err := filepath.Glob(filepath.Join("testdata", "agy", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(captures) == 0 {
		t.Fatal("no agy captures in testdata/agy")
	}
	for _, capture := range captures {
		t.Run(filepath.Base(capture), func(t *testing.T) {
			t.Parallel()
			file, err := os.Open(capture)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = file.Close() }()
			scanner := bufio.NewScanner(file)
			scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
			var kinds []string
			for scanner.Scan() {
				var event struct {
					Event  string          `json:"event"`
					Result json.RawMessage `json:"result"`
				}
				if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
					t.Fatalf("line %d is not a JSON event: %v", len(kinds)+1, err)
				}
				switch event.Event {
				case "init", "step_update", "result":
				default:
					t.Fatalf("line %d is a %q event, which agy does not write", len(kinds)+1, event.Event)
				}
				kinds = append(kinds, event.Event)
			}
			if err := scanner.Err(); err != nil {
				t.Fatal(err)
			}
			if len(kinds) == 0 || kinds[len(kinds)-1] != "result" || strings.Count(strings.Join(kinds, " "), "result") != 1 {
				t.Fatalf("the capture's events are %v; a whole run ends in one result", kinds)
			}
			if _, err := os.Stat(strings.TrimSuffix(capture, ".jsonl") + ".stderr"); err != nil {
				t.Fatalf("the capture has no stderr beside it: %v", err)
			}
		})
	}
}
