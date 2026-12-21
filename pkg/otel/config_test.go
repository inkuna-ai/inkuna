package otel

import (
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/pkg/extension"
)

func resolveText(t *testing.T, text string, env map[string]string) (plan, error) {
	t.Helper()
	var decoded settings
	if err := extension.DecodeConfig(section(t, text), &decoded); err != nil {
		return plan{}, err
	}
	return decoded.resolve(func(name string) string { return env[name] })
}

func TestTheSectionAndTheEnvironmentResolveToAPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		env        map[string]string
		check      func(plan) bool
	}{
		{"nothing set exports nothing", "", nil, func(p plan) bool { return !p.exporting() && p.maxAge == 7*24*time.Hour && p.serviceName == "inkuna" }},
		{"an HTTP endpoint takes each signal's path", "endpoint: https://collector.example.com:4318/\n", nil, func(p plan) bool {
			return p.traces && p.metrics && p.protocol == protocolHTTP && p.traceEndpoint == "https://collector.example.com:4318/v1/traces" &&
				p.metricEndpoint == "https://collector.example.com:4318/v1/metrics" && p.listen == ""
		}},
		{"a gRPC endpoint is used as it is", "endpoint: http://localhost:4317\nprotocol: grpc\n", nil, func(p plan) bool {
			return p.protocol == protocolGRPC && p.traceEndpoint == "http://localhost:4317" && p.metricEndpoint == "http://localhost:4317"
		}},
		{"the environment's endpoint is the SDK's to read", "endpoint: https://ignored.example.com\n", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://env.example.com"}, func(p plan) bool {
			return p.traces && p.metrics && p.traceEndpoint == "" && p.metricEndpoint == ""
		}},
		{"a signal's own endpoint turns on that signal", "", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://env.example.com/v1/traces"}, func(p plan) bool {
			return p.traces && !p.metrics
		}},
		{"the environment's protocol wins", "endpoint: https://c.example.com\nprotocol: grpc\n", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"}, func(p plan) bool {
			return p.protocol == protocolHTTP
		}},
		{"traces can be turned off", "endpoint: https://c.example.com\ntraces:\n  enabled: false\n", nil, func(p plan) bool { return !p.traces && p.metrics }},
		{"turning metrics off closes the scrape endpoint", "metrics:\n  enabled: false\n  prometheus:\n    listen: 127.0.0.1:9464\n", nil, func(p plan) bool {
			return !p.exporting()
		}},
		{"a scrape endpoint alone records metrics", "metrics:\n  interval: 15s\n  prometheus:\n    listen: 127.0.0.1:9464\n", nil, func(p plan) bool {
			return p.recording() && !p.metrics && !p.traces && p.interval == 15*time.Second
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved, err := resolveText(t, tc.text, tc.env)
			if err != nil || !tc.check(resolved) {
				t.Fatalf("resolved %+v, %v", resolved, err)
			}
		})
	}
}

func TestASectionThatCannotWorkIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		env        map[string]string
		says       string
	}{
		{"an unknown key", "endpont: https://c.example.com\n", nil, "endpont"},
		{"a header in the file", "headers:\n  authorization: Bearer token\n", nil, "headers"},
		{"an endpoint that is not a URL", "endpoint: collector:4318\n", nil, "http or https URL"},
		{"an endpoint with a query", "endpoint: https://collector.example.com:4318?foo=bar\n", nil, "without a query or fragment"},
		{"an endpoint with a bare query", "endpoint: https://collector.example.com:4318?\n", nil, "without a query or fragment"},
		{"an endpoint with a fragment", "endpoint: https://collector.example.com:4318#frag\n", nil, "without a query or fragment"},
		{"an unknown protocol", "protocol: http/json\n", nil, "must be grpc or http/protobuf"},
		{"an unknown protocol from the environment", "", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "thrift"}, "must be grpc"},
		{"a signal's protocol that differs", "protocol: grpc\n", map[string]string{"OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "http/protobuf"}, "one protocol serves both"},
		{"a zero duration", "maxAge: 0s\n", nil, "above zero"},
		{"a duration that is not one", "metrics:\n  interval: soon\n", nil, "above zero"},
		{"an address without a port", "metrics:\n  prometheus:\n    listen: localhost\n", nil, "host and port"},
		{"an attribute outside the allowlist", "metrics:\n  attributes: [run]\n", nil, `"run" is not one of`},
		{"an attribute named twice", "metrics:\n  attributes: [agent, agent]\n", nil, "named twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := resolveText(t, tc.text, tc.env)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want one saying %q", err, tc.says)
			}
		})
	}
}
