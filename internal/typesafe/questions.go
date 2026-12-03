package typesafe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Type names a kind of question, and of the answer it gets.
type Type string

const (
	TypeChoice Type = "choice"
	TypeScore  Type = "score"
	TypeNoul   Type = "noul"
)

// The API's limits on a question's criteria, checked before a request is
// sent so a planning call fails here, with the question named, rather than
// on a 422 that spends a retry budget on nothing.
const (
	MaxOptions = 255
	MinLevels  = 2
	MaxLevels  = 10
)

// Question is one typed question of a request. Instructions and the
// descriptions in its criteria may be a string or any JSON-encodable value;
// TypeSafe reads structured instructions better than prose, so callers pass
// objects.
type Question interface {
	Type() Type
	check() error
}

// Option is one answer a Choice offers: a name, which comes back as the
// answer, and what it means. A nil Description lets the name speak for
// itself.
type Option struct {
	Name        string
	Description any
}

// Choice asks Jev to pick one of its options.
type Choice struct {
	Instructions any
	Options      []Option
}

// Score asks Jev to place something on a rubric. Levels[i] describes level i:
// the API counts levels from 0.
type Score struct {
	Instructions any
	Levels       []any
}

// Noul asks Jev how likely a statement is to be true. True and False, when
// set, say what each answer means.
type Noul struct {
	Instructions any
	True         any
	False        any
}

func (Choice) Type() Type { return TypeChoice }
func (Score) Type() Type  { return TypeScore }
func (Noul) Type() Type   { return TypeNoul }

func (question Choice) check() error {
	if len(question.Options) == 0 || len(question.Options) > MaxOptions {
		return fmt.Errorf("a choice needs 1 to %d options, not %d", MaxOptions, len(question.Options))
	}
	seen := make(map[string]bool, len(question.Options))
	for _, option := range question.Options {
		if strings.TrimSpace(option.Name) == "" {
			return errors.New("a choice option needs a name")
		}
		if seen[option.Name] {
			return fmt.Errorf("choice option %q is offered twice", option.Name)
		}
		seen[option.Name] = true
	}
	return nil
}

func (question Score) check() error {
	if len(question.Levels) < MinLevels || len(question.Levels) > MaxLevels {
		return fmt.Errorf("a score needs %d to %d levels, not %d", MinLevels, MaxLevels, len(question.Levels))
	}
	return nil
}

func (Noul) check() error { return nil }

// concrete is a question as a value. A pointer to one is a Question too,
// since the methods take values, so it is accepted here and dereferenced;
// answers are then checked against the value, whichever form was passed.
func concrete(question Question) (Question, error) {
	switch asked := question.(type) {
	case Choice, Score, Noul:
		return asked, nil
	case *Choice:
		if asked != nil {
			return *asked, nil
		}
	case *Score:
		if asked != nil {
			return *asked, nil
		}
	case *Noul:
		if asked != nil {
			return *asked, nil
		}
	}
	return nil, errors.New("no question was given")
}

// MarshalJSON writes the options as an object in the caller's order. A Go
// map would sort them, and the order is the caller's to choose: it puts the
// likelier candidates first.
func (question Choice) MarshalJSON() ([]byte, error) {
	var criteria bytes.Buffer
	criteria.WriteByte('{')
	for index, option := range question.Options {
		if index > 0 {
			criteria.WriteByte(',')
		}
		name, err := json.Marshal(option.Name)
		if err != nil {
			return nil, err
		}
		description, err := json.Marshal(option.Description)
		if err != nil {
			return nil, fmt.Errorf("encode option %q: %w", option.Name, err)
		}
		criteria.Write(name)
		criteria.WriteByte(':')
		criteria.Write(description)
	}
	criteria.WriteByte('}')
	return json.Marshal(struct {
		Type         Type            `json:"type"`
		Instructions any             `json:"instructions"`
		Criteria     json.RawMessage `json:"criteria"`
	}{TypeChoice, question.Instructions, criteria.Bytes()})
}

func (question Score) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type         Type  `json:"type"`
		Instructions any   `json:"instructions"`
		Criteria     []any `json:"criteria"`
	}{TypeScore, question.Instructions, question.Levels})
}

func (question Noul) MarshalJSON() ([]byte, error) {
	type criteria struct {
		True  any `json:"true"`
		False any `json:"false"`
	}
	value := struct {
		Type         Type      `json:"type"`
		Instructions any       `json:"instructions"`
		Criteria     *criteria `json:"criteria,omitempty"`
	}{Type: TypeNoul, Instructions: question.Instructions}
	if question.True != nil || question.False != nil {
		value.Criteria = &criteria{question.True, question.False}
	}
	return json.Marshal(value)
}

// Answer is Jev's answer to one question. Which fields are set depends on
// Type:
//   - choice: Choice, Confidence, and Probabilities by option name;
//   - score: Score, the probability-weighted level counted from 0 (so it can
//     be fractional), Confidence, and Probabilities by level ("0", "1", ...);
//   - noul: Noul, the probability that the statement is true. A noul answer
//     carries no confidence.
type Answer struct {
	Type          Type
	Choice        string
	Score         float64
	Noul          float64
	Confidence    float64
	Probabilities map[string]float64
}

// wireAnswer is an answer as the API sends it.
type wireAnswer struct {
	Type          Type               `json:"type"`
	Choice        *string            `json:"choice"`
	Score         *float64           `json:"score"`
	Noul          *float64           `json:"noul"`
	Confidence    *float64           `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// answer checks a decoded answer against the question it answers, so a
// caller never reads a field the API left out as a zero it could trust.
func (wire wireAnswer) answer(question Question) (Answer, error) {
	if wire.Type != question.Type() {
		return Answer{}, fmt.Errorf("asked a %s question, got a %s answer", question.Type(), wire.Type)
	}
	for name, probability := range wire.Probabilities {
		if probability < 0 || probability > 1 {
			return Answer{}, fmt.Errorf("probability %g for %q is not between 0 and 1", probability, name)
		}
	}
	answer := Answer{Type: wire.Type, Probabilities: wire.Probabilities}
	switch asked := question.(type) {
	case Choice:
		if wire.Choice == nil || wire.Confidence == nil {
			return Answer{}, errors.New("choice answer without its choice or confidence")
		}
		if !slices.ContainsFunc(asked.Options, func(option Option) bool { return option.Name == *wire.Choice }) {
			return Answer{}, fmt.Errorf("choice answer %q is not one of the options", *wire.Choice)
		}
		answer.Choice, answer.Confidence = *wire.Choice, *wire.Confidence
	case Score:
		if wire.Score == nil || wire.Confidence == nil {
			return Answer{}, errors.New("score answer without its score or confidence")
		}
		if *wire.Score < 0 || *wire.Score > float64(len(asked.Levels)-1) {
			return Answer{}, fmt.Errorf("score answer %g is outside levels 0 to %d", *wire.Score, len(asked.Levels)-1)
		}
		answer.Score, answer.Confidence = *wire.Score, *wire.Confidence
	case Noul:
		if wire.Noul == nil {
			return Answer{}, errors.New("noul answer without its probability")
		}
		if *wire.Noul < 0 || *wire.Noul > 1 {
			return Answer{}, fmt.Errorf("noul answer %g is not a probability", *wire.Noul)
		}
		answer.Noul = *wire.Noul
	default:
		return Answer{}, fmt.Errorf("cannot check an answer to a %T", question)
	}
	if wire.Confidence != nil && (*wire.Confidence < 0 || *wire.Confidence > 1) {
		return Answer{}, fmt.Errorf("confidence %g is not between 0 and 1", *wire.Confidence)
	}
	return answer, nil
}
