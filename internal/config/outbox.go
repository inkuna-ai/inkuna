package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/event"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// OutboxConfig bounds what the outbox keeps for the sinks a module that
// embeds Inkuna registers, and narrows what each sink receives
// (docs/adr/019-sink-delivery.md). Every key is optional. Nothing here can
// add a sink or widen what one receives: sinks are compiled into the binary.
type OutboxConfig struct {
	// MaxBacklog is how many undelivered records a sink holds before the
	// oldest become dead letters.
	MaxBacklog *int `yaml:"maxBacklog,omitempty"`
	// MaxDeadLetters is how many dead letters a sink keeps before the
	// oldest are discarded and counted.
	MaxDeadLetters *int `yaml:"maxDeadLetters,omitempty"`
	// DeadLetterAfter is how long a sink may refuse one record before it
	// becomes a dead letter, as a Go duration.
	DeadLetterAfter string `yaml:"deadLetterAfter,omitempty"`
	// KeepDelivered is how long a record every sink of its kind has taken
	// stays in the outbox, as a Go duration.
	KeepDelivered string `yaml:"keepDelivered,omitempty"`
	// KeepDeadLetters is how long a dead letter is kept, as a Go duration.
	KeepDeadLetters string `yaml:"keepDeadLetters,omitempty"`
	// Sinks narrows each named sink, such as example/audit.
	Sinks map[string]OutboxSinkConfig `yaml:"sinks,omitempty"`
}

// OutboxSinkConfig narrows one sink.
type OutboxSinkConfig struct {
	// Kinds are the only kinds of record the sink receives.
	Kinds []string `yaml:"kinds"`
}

// OutboxSettings are the outbox's bounds as Inkuna applies them: the
// defaults, with what inkuna.yaml sets.
type OutboxSettings struct {
	MaxBacklog      int
	MaxDeadLetters  int
	DeadLetterAfter time.Duration
	KeepDelivered   time.Duration
	KeepDeadLetters time.Duration
	// Kinds narrows a sink, by name, to the kinds listed.
	Kinds map[string][]string
}

// DefaultOutbox is what ADR-019 decides when inkuna.yaml sets nothing.
func DefaultOutbox() OutboxSettings {
	return OutboxSettings{
		MaxBacklog:      100_000,
		MaxDeadLetters:  100_000,
		DeadLetterAfter: 24 * time.Hour,
		KeepDelivered:   30 * 24 * time.Hour,
		KeepDeadLetters: 90 * 24 * time.Hour,
	}
}

// Settings applies the section to the defaults. It assumes the section
// passed Problems, and keeps a default where a value would not.
func (outbox OutboxConfig) Settings() OutboxSettings {
	settings := DefaultOutbox()
	if outbox.MaxBacklog != nil && *outbox.MaxBacklog > 0 {
		settings.MaxBacklog = *outbox.MaxBacklog
	}
	if outbox.MaxDeadLetters != nil && *outbox.MaxDeadLetters > 0 {
		settings.MaxDeadLetters = *outbox.MaxDeadLetters
	}
	for _, entry := range []struct {
		target *time.Duration
		value  string
	}{
		{&settings.DeadLetterAfter, outbox.DeadLetterAfter},
		{&settings.KeepDelivered, outbox.KeepDelivered},
		{&settings.KeepDeadLetters, outbox.KeepDeadLetters},
	} {
		if parsed, err := time.ParseDuration(strings.TrimSpace(entry.value)); err == nil && parsed > 0 {
			*entry.target = parsed
		}
	}
	if len(outbox.Sinks) > 0 {
		settings.Kinds = make(map[string][]string, len(outbox.Sinks))
		for name, sink := range outbox.Sinks {
			settings.Kinds[name] = slices.Clone(sink.Kinds)
		}
	}
	return settings
}

// problems lists what is wrong with the section. A bound of zero or less is
// refused rather than read as off, so a typo cannot unbound the outbox, and
// a kind this version does not record is refused, since a sink narrowed to
// it would silently receive nothing.
func (outbox OutboxConfig) problems() []FieldError {
	problems := make([]FieldError, 0)
	report := func(field, format string, args ...any) {
		problems = append(problems, FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	for _, limit := range []struct {
		field string
		value *int
	}{
		{"outbox.maxBacklog", outbox.MaxBacklog},
		{"outbox.maxDeadLetters", outbox.MaxDeadLetters},
	} {
		if limit.value != nil && *limit.value <= 0 {
			report(limit.field, "%s must be a positive number of records", limit.field)
		}
	}
	for _, entry := range []struct{ field, value string }{
		{"outbox.deadLetterAfter", outbox.DeadLetterAfter},
		{"outbox.keepDelivered", outbox.KeepDelivered},
		{"outbox.keepDeadLetters", outbox.KeepDeadLetters},
	} {
		if strings.TrimSpace(entry.value) == "" {
			continue
		}
		if parsed, err := time.ParseDuration(strings.TrimSpace(entry.value)); err != nil || parsed <= 0 {
			report(entry.field, "%s %q must be a positive Go duration, such as 720h", entry.field, entry.value)
		}
	}
	names := make([]string, 0, len(outbox.Sinks))
	for name := range outbox.Sinks {
		names = append(names, name)
	}
	sort.Strings(names)
	// A kind of either sort is accepted here: which sort a sink takes is
	// known only once the build registers it, and the app checks it then.
	audit := extension.AuditKinds()
	var events []string
	for _, kind := range event.Kinds() {
		events = append(events, string(kind))
	}
	for _, name := range names {
		field := "outbox.sinks." + name + ".kinds"
		kinds := outbox.Sinks[name].Kinds
		if len(kinds) == 0 {
			report(field, "%s must list at least one kind; leave the sink out of the build to send it nothing", field)
		}
		seen := map[string]bool{}
		for _, kind := range kinds {
			switch {
			case !slices.Contains(audit, kind) && !slices.Contains(events, kind):
				report(field, "%s names %q, which is not a kind this version records (audit sinks: %s; event sinks: %s)", field, kind, strings.Join(audit, ", "), strings.Join(events, ", "))
			case seen[kind]:
				report(field, "%s names %q twice", field, kind)
			}
			seen[kind] = true
		}
	}
	return problems
}
