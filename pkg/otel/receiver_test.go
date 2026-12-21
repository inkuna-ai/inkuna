package otel

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// receiver is a fake OTLP/HTTP collector. It answers each export with
// refuse, while that is set, and otherwise keeps what it was sent.
type receiver struct {
	mu     sync.Mutex
	refuse int
	// partial is the partial success each trace export is answered with.
	partial *collectortrace.ExportTracePartialSuccess
	spans   []string
	metrics map[string]bool
	server  *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{metrics: map[string]bool{}}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err == nil && request.Header.Get("Content-Encoding") == "gzip" {
			var reader *gzip.Reader
			if reader, err = gzip.NewReader(bytes.NewReader(body)); err == nil {
				body, err = io.ReadAll(reader)
			}
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.refuse != 0 {
			http.Error(w, "refused", r.refuse)
			return
		}
		switch request.URL.Path {
		case "/v1/traces":
			var export collectortrace.ExportTraceServiceRequest
			if err := proto.Unmarshal(body, &export); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for _, resource := range export.ResourceSpans {
				for _, scope := range resource.ScopeSpans {
					for _, span := range scope.Spans {
						r.spans = append(r.spans, span.Name)
					}
				}
			}
			if r.partial != nil {
				answer, err := proto.Marshal(&collectortrace.ExportTraceServiceResponse{PartialSuccess: r.partial})
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/x-protobuf")
				_, _ = w.Write(answer)
				return
			}
		case "/v1/metrics":
			var export collectormetrics.ExportMetricsServiceRequest
			if err := proto.Unmarshal(body, &export); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for _, resource := range export.ResourceMetrics {
				for _, scope := range resource.ScopeMetrics {
					for _, m := range scope.Metrics {
						r.metrics[m.Name] = true
					}
				}
			}
		default:
			http.NotFound(w, request)
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *receiver) refusing(code int) {
	r.mu.Lock()
	r.refuse = code
	r.mu.Unlock()
}

// configured is an exporter with the SDK's real OTLP exporters, sending to
// endpoint.
func configured(t *testing.T, text string) (*exporter, extension.EventSink, extension.UsageSink) {
	t.Helper()
	x := &exporter{now: func() time.Time { return now }, getenv: func(string) string { return "" }}
	registrar := &fakeRegistrar{}
	if err := x.Register(registrar); err != nil {
		t.Fatal(err)
	}
	if err := x.Configure(section(t, text)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close(context.Background()) })
	return x, registrar.events, registrar.usage
}

// TestARunsSpansAndMetricsReachACollector sends a run's records through
// the SDK's OTLP/HTTP exporters to a fake collector.
func TestARunsSpansAndMetricsReachACollector(t *testing.T) {
	t.Parallel()
	collector := newReceiver(t)
	_, events, usage := configured(t, "endpoint: "+collector.server.URL+"\nmetrics:\n  interval: 50ms\n")
	feed := harness{events: events, usage: usage}
	runEvents, calls := runOf()
	feed.feed(t, runEvents, calls)
	collector.mu.Lock()
	spans := strings.Join(collector.spans, " ")
	collector.mu.Unlock()
	if spans != "inkuna.stage inkuna.check inkuna.check inkuna.stage inkuna.run inkuna.model_call inkuna.model_call" {
		t.Fatalf("the collector received %q, each span as its record was taken", spans)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		collector.mu.Lock()
		got := collector.metrics[metricCallTokens] && collector.metrics[metricRunDuration] && collector.metrics[metricCheckDuration]
		collector.mu.Unlock()
		if got {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the collector never received the metrics: %v", collector.metrics)
		}
	}
}

// A collector that refuses what no retry fixes makes the record a dead
// letter at once; one that is down, overloaded, or refuses a credential
// makes the outbox offer it again.
func TestARefusalIsPermanentOnlyWhenNoRetryCanPass(t *testing.T) {
	t.Parallel()
	collector := newReceiver(t)
	_, _, usage := configured(t, "endpoint: "+collector.server.URL+"\nmetrics:\n  enabled: false\n")
	_, calls := runOf()
	for _, tc := range []struct {
		code      int
		permanent bool
	}{
		{http.StatusBadRequest, true}, {http.StatusRequestEntityTooLarge, true},
		{http.StatusUnauthorized, false}, {http.StatusForbidden, false}, {http.StatusRequestTimeout, false}, {http.StatusTooManyRequests, false},
		{http.StatusInternalServerError, false}, {http.StatusServiceUnavailable, false},
	} {
		collector.refusing(tc.code)
		err := usage.Record(context.Background(), calls[1])
		if err == nil || extension.IsPermanent(err) != tc.permanent {
			t.Errorf("HTTP %d: err = %v, permanent %v; want permanent %v", tc.code, err, extension.IsPermanent(err), tc.permanent)
		}
	}
	collector.refusing(0)
	if err := usage.Record(context.Background(), calls[1]); err != nil {
		t.Fatalf("once the collector takes it, the record is taken: %v", err)
	}
	// A collector that is not there at all is refused, never permanently.
	unreachable := "http://" + closedAddress(t)
	_, _, gone := configured(t, "endpoint: "+unreachable+"\nmetrics:\n  enabled: false\n")
	if err := gone.Record(context.Background(), calls[1]); err == nil || extension.IsPermanent(err) {
		t.Fatalf("an unreachable collector: %v", err)
	}
}

// A collector that takes a span and rejects it, in a partial success,
// would reject it again, so the record becomes a dead letter. One that
// takes it with only a warning took it.
func TestASpanThePartialSuccessRejectedIsPermanent(t *testing.T) {
	t.Parallel()
	collector := newReceiver(t)
	_, _, usage := configured(t, "endpoint: "+collector.server.URL+"\nmetrics:\n  enabled: false\n")
	_, calls := runOf()
	collector.mu.Lock()
	collector.partial = &collectortrace.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: "timestamp out of range"}
	collector.mu.Unlock()
	if err := usage.Record(context.Background(), calls[1]); err == nil || !extension.IsPermanent(err) {
		t.Fatalf("a rejected span: %v, want a permanent refusal", err)
	}
	collector.mu.Lock()
	collector.partial = &collectortrace.ExportTracePartialSuccess{ErrorMessage: "attribute truncated"}
	collector.mu.Unlock()
	if err := usage.Record(context.Background(), calls[1]); err != nil {
		t.Fatalf("a span taken with a warning: %v, want it taken", err)
	}
	// A multiline partial-success warning with zero rejected spans is still
	// accepted, and one rejecting a span is still permanent.
	collector.mu.Lock()
	collector.partial = &collectortrace.ExportTracePartialSuccess{ErrorMessage: "line one\nline two"}
	collector.mu.Unlock()
	if err := usage.Record(context.Background(), calls[1]); err != nil {
		t.Fatalf("a span taken with a multiline warning: %v, want it taken", err)
	}
	collector.mu.Lock()
	collector.partial = &collectortrace.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: "line one\nline two"}
	collector.mu.Unlock()
	if err := usage.Record(context.Background(), calls[1]); err == nil || !extension.IsPermanent(err) {
		t.Fatalf("a rejected span with a multiline error: %v, want a permanent refusal", err)
	}
}

// Close (extension.Closer) flushes buffered metrics even before the periodic
// interval elapses and closes the Prometheus /metrics listener.
func TestCloseFlushesPendingMetricsAndClosesPrometheusListener(t *testing.T) {
	t.Parallel()
	collector := newReceiver(t)
	x, events, usage := configured(t, "endpoint: "+collector.server.URL+"\nmetrics:\n  interval: 10m\n  prometheus:\n    listen: 127.0.0.1:0\n")
	runEvents, calls := runOf()
	harness{events: events, usage: usage}.feed(t, runEvents, calls)
	address := x.current().listener.Addr().String()

	response, err := http.Get("http://" + address + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics before Close: %v", err)
	}
	_ = response.Body.Close()

	var closer extension.Closer = x
	if err := closer.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	collector.mu.Lock()
	flushed := collector.metrics[metricCallTokens] && collector.metrics[metricRunDuration]
	collector.mu.Unlock()
	if !flushed {
		t.Fatalf("Close did not flush pending metrics to the collector: %v", collector.metrics)
	}
	if response, err := http.Get("http://" + address + "/metrics"); err == nil {
		_ = response.Body.Close()
		t.Fatal("the /metrics listener still serves after Close")
	}
}

// closedAddress is an address nothing listens on.
func closedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	return address
}

func TestPrometheusScrapesTheMetricsAtTheAddressGiven(t *testing.T) {
	t.Parallel()
	x, events, usage := configured(t, "metrics:\n  prometheus:\n    listen: 127.0.0.1:0\n")
	runEvents, calls := runOf()
	harness{events: events, usage: usage}.feed(t, runEvents, calls)
	address := x.current().listener.Addr().String()
	response, err := http.Get("http://" + address + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	for _, want := range []string{"inkuna_model_call_tokens", "inkuna_run_duration", `inkuna_token_type="cache_read"`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("/metrics has no %s:\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "run-1") || strings.Contains(string(body), "task-1") {
		t.Errorf("/metrics names a run or a task:\n%s", body)
	}
	// Another start on the same address stops, naming it.
	other := &exporter{now: time.Now, getenv: func(string) string { return "" }}
	if err := other.Configure(section(t, "metrics:\n  prometheus:\n    listen: "+address+"\n")); err == nil || !strings.Contains(err.Error(), address) {
		t.Fatalf("a second listener on %s: %v", address, err)
	}
	// Configuring again with the same address serves it again, since the
	// last configuration gives it up first.
	if err := x.Configure(section(t, "metrics:\n  prometheus:\n    listen: "+address+"\n")); err != nil {
		t.Fatalf("configuring again on %s: %v", address, err)
	}
	if built := x.current(); len(built.readers) != 0 || built.metering != nil {
		t.Fatal("the metric readers were made before the first record, which has no provider to collect them yet")
	}
	// Configuring again without it closes the address.
	if err := x.Configure(section(t, "")); err != nil {
		t.Fatal(err)
	}
	if response, err := http.Get("http://" + address + "/metrics"); err == nil {
		_ = response.Body.Close()
		t.Fatal("the old address still serves after configuring again")
	}
}

// Inkuna's own binaries never link the SDK: only a module that embeds
// Inkuna and adds this extension does.
func TestInkunasBinariesLinkNoOpenTelemetry(t *testing.T) {
	t.Parallel()
	command := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".", "./cmd/inkunactl")
	command.Dir = "../.."
	command.Env = os.Environ()
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("list the binaries' dependencies: %v\n%s", err, stderr.String())
	}
	for dependency := range strings.FieldsSeq(string(out)) {
		if strings.HasPrefix(dependency, "go.opentelemetry.io/") || dependency == "github.com/inkuna-ai/inkuna/pkg/otel" {
			t.Errorf("Inkuna's binaries link %s", dependency)
		}
	}
}
