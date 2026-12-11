package baseline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Write replaces both files whole and leaves no temporary file behind, and
// what it wrote reads back as the baseline it was given.
func TestWriteReplacesBothFilesWhole(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	for _, name := range []string{"baseline.json", SchemaFile} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("an older version that is longer than the new one"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := Baseline{Format: FormatVersion, Seed: 7, Coverage: Coverage{GoTotal: Total{Statements: 10, Covered: 8, Percent: 80}}}
	if err := Write(directory, want, []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("the directory holds %d files, want baseline.json and the schema only", len(entries))
	}
	data, err := os.ReadFile(filepath.Join(directory, "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got Baseline
	if err := json.Unmarshal(data, &got); err != nil || got.Seed != 7 || got.Coverage.GoTotal != want.Coverage.GoTotal {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if schema, _ := os.ReadFile(filepath.Join(directory, SchemaFile)); string(schema) != "{}\n" {
		t.Fatalf("schema %q", schema)
	}
}
