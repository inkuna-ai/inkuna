package plandoc

import (
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func plan() (domain.TaskSpec, domain.WorkflowSpec) {
	task := domain.TaskSpec{Version: 1, ID: "task", Title: "Add a flag", Kind: domain.TaskImplementation, Objective: "Add --dry-run", Repository: "/repo"}
	workflow := domain.WorkflowSpec{Version: 1, ID: "workflow", TaskID: "task", Steps: []domain.WorkflowStep{{ID: "implement", Title: "Implement", Kind: domain.StepAgent}}}
	return task, workflow
}

func TestTheDocumentIsCanonical(t *testing.T) {
	t.Parallel()
	task, workflow := plan()
	document, digest, err := Encode(task, workflow)
	if err != nil {
		t.Fatal(err)
	}
	// No space between tokens; the title and objective hold the only spaces.
	if text := string(document); strings.Contains(text, "\n") || strings.Contains(text, `": `) || strings.Contains(text, `, "`) || strings.Contains(text, "{ ") {
		t.Fatalf("the document has insignificant space: %s", document)
	}
	// Keys are sorted at every level: documentVersion, task, workflow.
	if !strings.HasPrefix(string(document), `{"documentVersion":1,"task":{`) || strings.Index(string(document), `"task":`) > strings.Index(string(document), `"workflow":`) {
		t.Fatalf("the document's keys are not sorted: %s", document)
	}
	again, err := Canonical(document)
	if err != nil || string(again) != string(document) {
		t.Fatalf("canonical form is not stable: %s %v", again, err)
	}
	if len(digest) != 64 || strings.ToLower(digest) != digest {
		t.Fatalf("digest = %q, want lower-case hex SHA-256", digest)
	}
	if same, err := Digest(task, workflow); err != nil || same != digest {
		t.Fatalf("Digest = %q %v, want %q", same, err, digest)
	}
}

func TestAnyChangeChangesTheDigest(t *testing.T) {
	t.Parallel()
	task, workflow := plan()
	before, err := Digest(task, workflow)
	if err != nil {
		t.Fatal(err)
	}
	task.Title = "Add a --dry-run flag"
	afterTask, _ := Digest(task, workflow)
	task, _ = plan()
	workflow.Steps[0].Agent = "implementer"
	afterWorkflow, _ := Digest(task, workflow)
	if afterTask == before || afterWorkflow == before || afterTask == afterWorkflow {
		t.Fatalf("digests %s %s %s must all differ", before, afterTask, afterWorkflow)
	}
}

func TestCanonicalSortsKeysAndKeepsNumbers(t *testing.T) {
	t.Parallel()
	got, err := Canonical([]byte("{\n  \"b\": 1,\n  \"a\": {\"z\": 12345678901234567890, \"y\": [3, 2.50]}\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a":{"y":[3,2.50],"z":12345678901234567890},"b":1}`; string(got) != want {
		t.Fatalf("canonical = %s, want %s", got, want)
	}
}

func TestADocumentOfAnotherVersionIsRefused(t *testing.T) {
	t.Parallel()
	task, workflow := plan()
	document, _, err := Encode(task, workflow)
	if err != nil {
		t.Fatal(err)
	}
	read, err := Decode(document)
	if err != nil || read.Task.Title != task.Title || read.Workflow.Steps[0].ID != "implement" {
		t.Fatalf("decode = %+v %v", read, err)
	}
	for body, want := range map[string]string{
		`{"documentVersion":2,"task":{},"workflow":{}}`: "version 2",
		`{"task":{},"workflow":{}}`:                     "no documentVersion",
		`[1,2]`:                                         "not a JSON object",
	} {
		if _, err := Decode([]byte(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("decode %s = %v, want %q", body, err, want)
		}
	}
}
