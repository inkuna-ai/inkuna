package baseline

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

const root = "../.."

// The committed schema is what domain.RunEvent is now. A change to the
// event's fields, their docs, its kinds, or the payload keys Inkuna sets
// fails here until task baseline writes the schema again.
func TestTheRunEventSchemaIsCurrent(t *testing.T) {
	t.Parallel()
	generated, _, err := GenerateEventSchema(root)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile(filepath.Join(root, Directory, SchemaFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generated, committed) {
		t.Fatalf("%s/%s is stale: write it again with go run ./cmd/baseline -schema", Directory, SchemaFile)
	}
}

func TestTheSchemaDescribesEveryFieldOfARunEvent(t *testing.T) {
	t.Parallel()
	generated, info, err := GenerateEventSchema(root)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
		Defs       map[string]any            `json:"$defs"`
	}
	if err := json.Unmarshal(generated, &schema); err != nil {
		t.Fatal(err)
	}
	event := reflect.TypeFor[domain.RunEvent]()
	for index := range event.NumField() {
		name, _, _ := strings.Cut(event.Field(index).Tag.Get("json"), ",")
		if name == "-" {
			// Not written, so not in the schema.
			continue
		}
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("the schema lacks %s", name)
		}
	}
	for _, name := range []string{"version", "runId", "sequence", "timestamp", "kind", "summary"} {
		if !slices.Contains(schema.Required, name) {
			t.Errorf("%s is not required", name)
		}
	}
	if slices.Contains(schema.Required, "payload") {
		t.Error("payload is omitted when empty, so it is not required")
	}
	for _, name := range []string{"ArtifactRef", "Usage", "FileRead"} {
		if _, ok := schema.Defs[name]; !ok {
			t.Errorf("the schema does not define %s", name)
		}
	}
	if timestamp := schema.Properties["timestamp"]; timestamp["format"] != "date-time" {
		t.Errorf("timestamp: %v", timestamp)
	}
	for _, kind := range []domain.EventKind{domain.EventLifecycle, domain.EventTool, domain.EventFile, domain.EventComplete} {
		if !slices.Contains(info.Kinds, string(kind)) {
			t.Errorf("kinds %v lack %s", info.Kinds, kind)
		}
	}
	if info.ContractVersion != domain.ContractVersion {
		t.Errorf("contract version %d", info.ContractVersion)
	}
	for _, want := range []PayloadKey{{Key: "line", Package: "internal/runtime"}, {Key: "trackerWrite", Package: "internal/app"}, {Key: "trackerChange", Package: "internal/app"}} {
		if !slices.Contains(info.PayloadKeys, want) {
			t.Errorf("payload keys %v lack %v", info.PayloadKeys, want)
		}
	}
}
