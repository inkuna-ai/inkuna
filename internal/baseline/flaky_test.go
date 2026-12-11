package baseline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A flaky test that is renamed, moved, or deleted leaves the list, so the
// list names only tests that exist.
func TestEveryListedFlakyTestExists(t *testing.T) {
	t.Parallel()
	tests, err := ReadFlaky(filepath.Join(root, Directory, "flaky.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) == 0 {
		t.Fatal("the flaky list is empty; an empty list is [] with a note in docs/baseline.md")
	}
	for _, test := range tests {
		sources, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(test.Package), "*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, source := range sources {
			data, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "func "+test.Test+"(") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("flaky.json lists %s in %s, which has no such test", test.Test, test.Package)
		}
	}
}

func TestReadFlakyRefusesUnknownKeysAndEmptyFields(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	for name, content := range map[string]string{
		"unknown key": `[{"test":"TestA","package":"internal/a","platforms":["Linux"],"issue":1,"seen":["run"],"failure":"a","owner":"me"}]`,
		"no issue":    `[{"test":"TestA","package":"internal/a","platforms":["Linux"],"seen":["run"],"failure":"a"}]`,
		"two values":  `[] []`,
	} {
		path := filepath.Join(directory, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFlaky(path); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
}
