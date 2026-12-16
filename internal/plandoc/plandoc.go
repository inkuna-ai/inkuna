// Package plandoc is the plan document (docs/adr/012-engine-on-local.md):
// the whole plan, the task and its workflow, as the JSON object the engine
// gives a caller to read and edit, and the digest that names one version of
// it. Approvals bind the same digest, so a caller holds one per version.
package plandoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// Version is the document version this build writes, and the only one it
// reads.
const Version = 1

// Document is a plan as one JSON object. Its fields are the task's and the
// workflow's as Inkuna stores them; none is promised one by one.
type Document struct {
	DocumentVersion int                 `json:"documentVersion"`
	Task            domain.TaskSpec     `json:"task"`
	Workflow        domain.WorkflowSpec `json:"workflow"`
}

// Encode is the plan's document in its canonical form, and its digest.
func Encode(task domain.TaskSpec, workflow domain.WorkflowSpec) (json.RawMessage, string, error) {
	data, err := json.Marshal(Document{DocumentVersion: Version, Task: task, Workflow: workflow})
	if err != nil {
		return nil, "", fmt.Errorf("encode the plan document: %w", err)
	}
	canonical, err := Canonical(data)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(canonical)
	return canonical, hex.EncodeToString(sum[:]), nil
}

// Digest names a version of a plan: the SHA-256, in lower-case hex, of its
// document's canonical form.
func Digest(task domain.TaskSpec, workflow domain.WorkflowSpec) (string, error) {
	_, digest, err := Encode(task, workflow)
	return digest, err
}

// Decode reads a document a caller sent. One of another version, or one
// that is not a document, is refused with the reason.
func Decode(data []byte) (Document, error) {
	var version struct {
		DocumentVersion *int `json:"documentVersion"`
	}
	if err := json.Unmarshal(data, &version); err != nil {
		return Document{}, fmt.Errorf("the plan document is not a JSON object: %w", err)
	}
	switch {
	case version.DocumentVersion == nil:
		return Document{}, fmt.Errorf("the plan document has no documentVersion; this engine reads version %d", Version)
	case *version.DocumentVersion != Version:
		return Document{}, fmt.Errorf("the plan document is version %d; this engine reads version %d", *version.DocumentVersion, Version)
	}
	var document Document
	if err := json.Unmarshal(data, &document); err != nil {
		return Document{}, fmt.Errorf("read the plan document: %w", err)
	}
	return document, nil
}

// Canonical is data in canonical form: object keys sorted by their bytes in
// UTF-8, no insignificant space, and numbers and strings as encoding/json
// writes them. Numbers are kept as written, so a large integer keeps every
// digit.
func Canonical(data []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("read JSON to make it canonical: %w", err)
	}
	// encoding/json writes a map's keys sorted and a json.Number as it
	// was read, with no space between tokens.
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("write canonical JSON: %w", err)
	}
	return canonical, nil
}
