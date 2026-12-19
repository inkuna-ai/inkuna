package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	pkgengine "github.com/inkuna-ai/inkuna/pkg/engine"
	"github.com/inkuna-ai/inkuna/pkg/event"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

// isNonInteractive reports whether the CLI must run without prompting on stdin:
// true when --non-interactive is set or when stdin is not a terminal.
func isNonInteractive(flagSet bool, stdin io.Reader) bool {
	if flagSet {
		return true
	}
	file, ok := stdin.(*os.File)
	if !ok {
		return true
	}
	return !term.IsTerminal(int(file.Fd()))
}

// isCheckpointGate reports whether a decision kind is a durable checkpoint
// that outlives the foreground CLI process (ADR-002). Only review gates are;
// mid-step decisions stop a noninteractive run with exitNeedsInput when
// unanswered.
func isCheckpointGate(kind event.GateKind) bool {
	return kind == event.GateReview
}

// answersFileVersion is the only supported schema version for --answers files.
const answersFileVersion = 1

// answersFile is the strict wire format of --answers FILE (YAML or JSON).
// Unknown keys are rejected at decode time so blanket auto-approve keys or
// typos cannot silently pass.
type answersFile struct {
	Version int            `yaml:"version" json:"version"`
	Answers *[]answerEntry `yaml:"answers" json:"answers"`
}

// answerEntry is one explicit, single-use mid-step decision answer. Review
// gates are forbidden in --answers (they must be answered with workflow
// approve naming a decision ID the caller inspected, per ADR-011 and ADR-017).
type answerEntry struct {
	Stage    string         `yaml:"stage" json:"stage"`
	Kind     event.GateKind `yaml:"kind" json:"kind"`
	Round    int            `yaml:"round,omitempty" json:"round,omitempty"`
	Question string         `yaml:"question,omitempty" json:"question,omitempty"`
	Asks     []string       `yaml:"asks,omitempty" json:"asks,omitempty"`
	Text     *string        `yaml:"text,omitempty" json:"text,omitempty"`
	Allow    *bool          `yaml:"allow,omitempty" json:"allow,omitempty"`
}

// answerBook holds validated explicit mid-step decision answers and tracks
// which ones have been consumed. Decode-time overlap checking guarantees at
// most one entry can match any decision, and each entry is single-use.
type answerBook struct {
	entries []answerEntry
	used    []bool
}

// loadAnswerBook reads and strictly validates an --answers file from disk.
func loadAnswerBook(path string) (*answerBook, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, usageError{err: fmt.Errorf("read answers file %s: %w", path, err)}
	}
	book, err := parseAnswerBook(data)
	if err != nil {
		return nil, usageError{err: fmt.Errorf("parse answers file %s: %w", path, err)}
	}
	return book, nil
}

// parseAnswerBook strictly decodes and validates YAML or JSON bytes into an
// answerBook. Every syntax, schema, unknown-key, forbidden-kind, or overlap
// error is wrapped as a usageError so callers report exitInvalid (2) before
// opening the engine.
func parseAnswerBook(data []byte) (*answerBook, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, usageError{err: errors.New("answers file is empty")}
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var file answersFile
	if err := decoder.Decode(&file); err != nil {
		return nil, usageError{err: fmt.Errorf("decode answers: %w", err)}
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, usageError{err: errors.New("answers file must contain a single document")}
		}
		return nil, usageError{err: fmt.Errorf("decode trailing answers document: %w", err)}
	}
	if file.Version != answersFileVersion {
		return nil, usageError{err: fmt.Errorf("unsupported answers version %d (must be %d)", file.Version, answersFileVersion)}
	}
	if file.Answers == nil {
		return nil, usageError{err: errors.New("answers file must define an answers list")}
	}
	entries := make([]answerEntry, len(*file.Answers))
	for i, entry := range *file.Answers {
		normalized, err := validateAnswerEntry(i+1, entry)
		if err != nil {
			return nil, usageError{err: err}
		}
		entries[i] = normalized
	}
	for i := range entries {
		for j := i + 1; j < len(entries); j++ {
			if entriesCanOverlap(entries[i], entries[j]) {
				return nil, usageError{
					err: fmt.Errorf("answers %d and %d could match the same decision (stage %q, kind %q); use distinct round or question values", i+1, j+1, entries[i].Stage, entries[i].Kind),
				}
			}
		}
	}
	return &answerBook{
		entries: entries,
		used:    make([]bool, len(entries)),
	}, nil
}

func validateAnswerEntry(index int, entry answerEntry) (answerEntry, error) {
	prefix := fmt.Sprintf("answer %d", index)
	entry.Stage = strings.TrimSpace(entry.Stage)
	if entry.Stage == "" {
		return answerEntry{}, fmt.Errorf("%s: stage is required", prefix)
	}
	if hasWildcard(entry.Stage) {
		return answerEntry{}, fmt.Errorf("%s: stage %q must be an exact stage ID, not a wildcard", prefix, entry.Stage)
	}
	if entry.Kind == event.GateReview {
		return answerEntry{}, fmt.Errorf("%s: review gates cannot be pre-approved in --answers (use inkunactl workflow approve)", prefix)
	}
	if !slices.Contains(event.GateKinds(), entry.Kind) {
		return answerEntry{}, fmt.Errorf("%s: unknown gate kind %q", prefix, entry.Kind)
	}
	if entry.Round < 0 {
		return answerEntry{}, fmt.Errorf("%s: round must be >= 0", prefix)
	}

	switch entry.Kind {
	case event.GateInput, event.GateCheck:
		if len(entry.Asks) > 0 {
			return answerEntry{}, fmt.Errorf("%s: asks is only allowed for permission answers", prefix)
		}
		if entry.Allow != nil {
			return answerEntry{}, fmt.Errorf("%s: allow is not allowed for %s answers", prefix, entry.Kind)
		}
		if entry.Text == nil || strings.TrimSpace(*entry.Text) == "" {
			return answerEntry{}, fmt.Errorf("%s: text is required for %s answers", prefix, entry.Kind)
		}

	case event.GatePermission:
		if len(entry.Asks) == 0 {
			return answerEntry{}, fmt.Errorf("%s: permission answers must list exact asks", prefix)
		}
		seenAsks := make(map[string]struct{}, len(entry.Asks))
		asks := make([]string, 0, len(entry.Asks))
		for _, rawAsk := range entry.Asks {
			ask := strings.TrimSpace(rawAsk)
			if ask == "" {
				return answerEntry{}, fmt.Errorf("%s: permission ask must not be empty", prefix)
			}
			// Unlike stage IDs (which reject any glob metacharacter), asks are
			// exact worker command strings matched verbatim (pkg/engine/reads.go),
			// so *, ?, [, and ] can be literal arguments such as
			// `find . -name '*.go'`. Only bare wildcard grants ("*" / "**")
			// are rejected here.
			if ask == "*" || ask == "**" {
				return answerEntry{}, fmt.Errorf("%s: permission ask %q must name an exact command or tool, not a wildcard", prefix, ask)
			}
			if _, dup := seenAsks[ask]; dup {
				return answerEntry{}, fmt.Errorf("%s: duplicate permission ask %q", prefix, ask)
			}
			seenAsks[ask] = struct{}{}
			asks = append(asks, ask)
		}
		entry.Asks = asks
		if entry.Text != nil {
			return answerEntry{}, fmt.Errorf("%s: text is not allowed for permission answers", prefix)
		}
		if entry.Allow == nil {
			return answerEntry{}, fmt.Errorf("%s: allow is required for permission answers", prefix)
		}

	case event.GateSignIn:
		if len(entry.Asks) > 0 {
			return answerEntry{}, fmt.Errorf("%s: asks is only allowed for permission answers", prefix)
		}
		if entry.Text != nil {
			return answerEntry{}, fmt.Errorf("%s: text is not allowed for sign-in answers", prefix)
		}
		if entry.Allow == nil {
			return answerEntry{}, fmt.Errorf("%s: allow is required for sign-in answers", prefix)
		}
		if *entry.Allow {
			return answerEntry{}, fmt.Errorf("%s: sign-in only accepts allow: false (skip) in noninteractive mode; signing in requires a person", prefix)
		}
	}

	return entry, nil
}

// entriesCanOverlap reports whether two entries could match the same pending
// decision, checked at decode time so ambiguity fails before opening the engine.
func entriesCanOverlap(a, b answerEntry) bool {
	if a.Stage != b.Stage || a.Kind != b.Kind {
		return false
	}
	if a.Round > 0 && b.Round > 0 && a.Round != b.Round {
		return false
	}
	if a.Question != "" && b.Question != "" && a.Question != b.Question {
		return false
	}
	if a.Kind == event.GatePermission && !sameAskSet(a.Asks, b.Asks) {
		return false
	}
	return true
}

func hasWildcard(value string) bool {
	return strings.ContainsAny(value, "*?[]")
}

// match finds the unique unused answer matching decision, consumes it, and
// builds the engine.DecideRequest bound to the decision's ID, run, stage, and
// round. A nil book never matches, and review gates never match.
func (book *answerBook) match(decision pkgengine.Decision, opID pkgengine.OperationID) (pkgengine.DecideRequest, bool, error) {
	if book == nil || len(book.entries) == 0 || decision.Kind == event.GateReview {
		return pkgengine.DecideRequest{}, false, nil
	}
	idx := -1
	for i, entry := range book.entries {
		if book.used[i] {
			continue
		}
		if entryMatchesDecision(entry, decision) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return pkgengine.DecideRequest{}, false, nil
	}
	entry := book.entries[idx]
	if decision.Kind == event.GateCheck && len(decision.Options) > 0 && !slices.Contains(decision.Options, *entry.Text) {
		return pkgengine.DecideRequest{}, false, usageError{
			err: fmt.Errorf("answer %q for stage %q check is not one of the allowed options %v", *entry.Text, decision.Stage, decision.Options),
		}
	}
	book.used[idx] = true
	request := pkgengine.DecideRequest{
		SchemaVersion: pkgengine.SchemaVersion,
		OperationID:   opID,
		Decision:      decision.ID,
		Run:           decision.Run,
		Stage:         decision.Stage,
		Round:         decision.Round,
	}
	switch decision.Kind {
	case event.GateInput, event.GateCheck:
		request.Text = *entry.Text
	case event.GatePermission, event.GateSignIn:
		allow := *entry.Allow
		request.Allow = &allow
	}
	return request, true, nil
}

// remaining reports how many answers in the book have not yet been consumed.
func (book *answerBook) remaining() int {
	if book == nil {
		return 0
	}
	count := 0
	for _, used := range book.used {
		if !used {
			count++
		}
	}
	return count
}

func entryMatchesDecision(entry answerEntry, decision pkgengine.Decision) bool {
	if entry.Stage != decision.Stage || entry.Kind != decision.Kind {
		return false
	}
	if entry.Round > 0 && entry.Round != decision.Round {
		return false
	}
	if entry.Question != "" && entry.Question != decision.Question {
		return false
	}
	if decision.Kind == event.GatePermission {
		return sameAskSet(entry.Asks, decision.Asks)
	}
	return true
}

func sameAskSet(want, got []string) bool {
	if len(want) != len(got) {
		return false
	}
	left := slices.Clone(want)
	right := slices.Clone(got)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}
