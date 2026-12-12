package docs

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Inkuna's own docs follow the contract they document.
func TestInkunaDocsFollowTheContract(t *testing.T) {
	index, err := Discover("../..", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(index) == 0 {
		t.Fatal("expected Inkuna's docs to be indexed")
	}
	for _, doc := range index {
		if len(doc.Problems) > 0 {
			t.Errorf("%s: %v", doc.Path, doc.Problems)
		}
	}
}

// Inkuna's architecture decision records follow docs/adr/README.md: each is
// numbered, titled by its number, and listed in the index, so the index is
// the one place to find every decision.
func TestInkunaDecisionRecords(t *testing.T) {
	index, err := Discover("../..", "")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("../../docs/adr/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range decisionRecordProblems(index, string(readme)) {
		t.Error(problem)
	}
}

func TestDecisionRecordProblems(t *testing.T) {
	readme := "# Records\n\n## Index\n\n| [ADR-001](001-headless-api.md) | Headless API | current |\n"
	tests := []struct {
		name string
		docs []Doc
		want []string
	}{
		{"listed and titled", []Doc{{Path: "adr/001-headless-api.md", Title: "ADR-001: Name the headless API"}}, nil},
		{"README and template are not records", []Doc{{Path: "adr/README.md", Title: "Records"}, {Path: "adr/template.md", Title: "ADR-NNN: x"}}, nil},
		{"docs outside adr are ignored", []Doc{{Path: "architecture.md", Title: "Architecture"}}, nil},
		{"bad file name", []Doc{{Path: "adr/1-headless-api.md", Title: "ADR-001: x"}}, []string{
			"adr/1-headless-api.md: name a decision record NNN-short-title.md",
		}},
		{"title without its number", []Doc{{Path: "adr/001-headless-api.md", Title: "Name the headless API"}}, []string{
			`adr/001-headless-api.md: title "Name the headless API" must start with "ADR-001: "`,
		}},
		{"not in the index", []Doc{{Path: "adr/002-service.md", Title: "ADR-002: Run as a service"}}, []string{
			"adr/002-service.md: not listed in the index in docs/adr/README.md",
		}},
		{"number used twice", []Doc{
			{Path: "adr/001-headless-api.md", Title: "ADR-001: x"},
			{Path: "adr/001-other.md", Title: "ADR-001: y"},
		}, []string{
			"adr/001-other.md: not listed in the index in docs/adr/README.md",
			"adr/001-other.md: ADR-001 is also adr/001-headless-api.md",
		}},
		{"folder inside adr", []Doc{{Path: "adr/old/001-headless-api.md", Title: "ADR-001: x"}}, []string{
			"adr/old/001-headless-api.md: decision records go directly in docs/adr",
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := decisionRecordProblems(test.docs, readme); !slices.Equal(got, test.want) {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

var recordName = regexp.MustCompile(`^([0-9]{3})-[a-z0-9]+(-[a-z0-9]+)*\.md$`)

// decisionRecordProblems checks the records under adr/ in a docs index
// against the index section of docs/adr/README.md.
func decisionRecordProblems(index []Doc, readme string) []string {
	_, listed, _ := strings.Cut(readme, "\n## Index\n")
	var problems []string
	numbers := map[string]string{}
	for _, doc := range index {
		name, ok := strings.CutPrefix(doc.Path, "adr/")
		if !ok || name == "README.md" || name == "template.md" {
			continue
		}
		if strings.Contains(name, "/") {
			problems = append(problems, doc.Path+": decision records go directly in docs/adr")
			continue
		}
		match := recordName.FindStringSubmatch(name)
		if match == nil {
			problems = append(problems, doc.Path+": name a decision record NNN-short-title.md")
			continue
		}
		prefix := "ADR-" + match[1] + ": "
		if !strings.HasPrefix(doc.Title, prefix) {
			problems = append(problems, fmt.Sprintf("%s: title %q must start with %q", doc.Path, doc.Title, prefix))
		}
		if !strings.Contains(listed, "]("+name+")") {
			problems = append(problems, doc.Path+": not listed in the index in docs/adr/README.md")
		}
		if other, taken := numbers[match[1]]; taken {
			problems = append(problems, fmt.Sprintf("%s: ADR-%s is also %s", doc.Path, match[1], other))
		} else {
			numbers[match[1]] = doc.Path
		}
	}
	return problems
}
