package otel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"

	"go.opentelemetry.io/otel/trace"
)

// The span names ADR-020 defines. They are a public format: dashboards and
// alerts are built on them.
const (
	spanRun       = "inkuna.run"
	spanStage     = "inkuna.stage"
	spanCheck     = "inkuna.check"
	spanModelCall = "inkuna.model_call"
)

// digest is SHA-256 of each part followed by a zero byte, so no two lists of
// parts run together into the same input.
func digest(parts ...string) [sha256.Size]byte {
	hash := sha256.New()
	for _, part := range parts {
		hash.Write([]byte(part))
		hash.Write([]byte{0})
	}
	var sum [sha256.Size]byte
	copy(sum[:], hash.Sum(nil))
	return sum
}

// traceID is a task's trace: every run of the task and its planning calls
// share it.
func traceID(installation, task string) trace.TraceID {
	sum := digest("inkuna/trace", installation, task)
	var id trace.TraceID
	copy(id[:], sum[:])
	if !id.IsValid() {
		id[len(id)-1] = 1
	}
	return id
}

// spanID names a span by its name and key, so the same record always makes
// the same span and a redelivery sends it again under its ID.
func spanID(installation, name string, key ...string) trace.SpanID {
	sum := digest(append([]string{"inkuna/span", installation, name}, key...)...)
	var id trace.SpanID
	copy(id[:], sum[:])
	if !id.IsValid() {
		id[len(id)-1] = 1
	}
	return id
}

// idsKey carries the IDs the next span is to have.
type idsKey struct{}

type ids struct {
	trace trace.TraceID
	span  trace.SpanID
}

// withIDs is ctx with the IDs the span started in it takes.
func withIDs(ctx context.Context, traceID trace.TraceID, spanID trace.SpanID) context.Context {
	return context.WithValue(ctx, idsKey{}, ids{trace: traceID, span: spanID})
}

// idGenerator gives each span the IDs its record derives, so the SDK builds
// the span itself with them. A span started without them, which pkg/otel
// never does, gets random ones.
type idGenerator struct{}

// NewIDs is the trace and span ID of a span with no parent.
func (idGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if given, ok := ctx.Value(idsKey{}).(ids); ok {
		return given.trace, given.span
	}
	var traceID trace.TraceID
	var spanID trace.SpanID
	_, _ = rand.Read(traceID[:])
	_, _ = rand.Read(spanID[:])
	return traceID, spanID
}

// NewSpanID is the span ID of a span under a parent in traceID.
func (generator idGenerator) NewSpanID(ctx context.Context, traceID trace.TraceID) trace.SpanID {
	if given, ok := ctx.Value(idsKey{}).(ids); ok && given.trace == traceID {
		return given.span
	}
	_, span := generator.NewIDs(context.Background())
	return span
}
