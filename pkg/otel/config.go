package otel

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// The protocols an OTLP exporter can use, as OTEL_EXPORTER_OTLP_PROTOCOL
// names them.
const (
	protocolGRPC = "grpc"
	protocolHTTP = "http/protobuf"
)

const (
	defaultServiceName = "inkuna"
	defaultMaxAge      = 7 * 24 * time.Hour
	defaultInterval    = time.Minute
	// exportTimeout bounds one export, well inside the minute the outbox
	// gives a sink's call, so a collector that hangs is a refusal the outbox
	// retries rather than a call it abandons.
	exportTimeout = 30 * time.Second
)

// optional are the metric attributes extensions.otel.metrics.attributes may
// add, each bounded by what a data directory holds but able to grow with it.
var optional = []string{"project", "agent", "stage"}

// settings is the extensions.otel section of inkuna.yaml. Every key is
// optional.
type settings struct {
	Endpoint    string   `yaml:"endpoint"`
	Protocol    string   `yaml:"protocol"`
	ServiceName string   `yaml:"serviceName"`
	MaxAge      duration `yaml:"maxAge"`
	Traces      struct {
		Enabled *bool `yaml:"enabled"`
	} `yaml:"traces"`
	Metrics struct {
		Enabled    *bool    `yaml:"enabled"`
		Interval   duration `yaml:"interval"`
		Attributes []string `yaml:"attributes"`
		Prometheus struct {
			Listen string `yaml:"listen"`
		} `yaml:"prometheus"`
	} `yaml:"metrics"`
}

// duration is a Go duration in inkuna.yaml, such as 168h. Zero or less is
// refused, so a bound cannot be turned off by mistake.
type duration time.Duration

// UnmarshalYAML reads a Go duration string.
func (value *duration) UnmarshalYAML(node *yaml.Node) error {
	var text string
	if err := node.Decode(&text); err != nil {
		return fmt.Errorf("line %d: a duration is text such as 60s or 168h", node.Line)
	}
	parsed, err := time.ParseDuration(strings.TrimSpace(text))
	if err != nil || parsed <= 0 {
		return fmt.Errorf("line %d: %q is not a duration above zero, such as 60s or 168h", node.Line, text)
	}
	*value = duration(parsed)
	return nil
}

// plan is what the settings and the environment resolve to: whether each
// signal is exported, where, and how.
type plan struct {
	protocol string
	// traceEndpoint and metricEndpoint are the URLs to pass the exporters,
	// empty when the environment names the endpoint, which the SDK then
	// reads itself.
	traceEndpoint, metricEndpoint string
	traces, metrics               bool
	listen                        string
	serviceName                   string
	maxAge, interval              time.Duration
	// envInterval is whether OTEL_METRIC_EXPORT_INTERVAL is set, which the
	// SDK reads in place of interval.
	envInterval bool
	attributes  map[string]bool
}

// resolve checks the settings and applies the environment, which overrides
// inkuna.yaml as it does everywhere. getenv is os.Getenv outside tests.
func (s settings) resolve(getenv func(string) string) (plan, error) {
	resolved := plan{
		serviceName: cmpOr(s.ServiceName, defaultServiceName),
		maxAge:      cmpOr(time.Duration(s.MaxAge), defaultMaxAge),
		interval:    cmpOr(time.Duration(s.Metrics.Interval), defaultInterval),
		attributes:  map[string]bool{},
		listen:      strings.TrimSpace(s.Metrics.Prometheus.Listen),
		envInterval: getenv("OTEL_METRIC_EXPORT_INTERVAL") != "",
	}
	resolved.protocol = cmpOr(getenv("OTEL_EXPORTER_OTLP_PROTOCOL"), s.Protocol, protocolHTTP)
	if resolved.protocol != protocolGRPC && resolved.protocol != protocolHTTP {
		return plan{}, fmt.Errorf("protocol %q must be %s or %s", resolved.protocol, protocolGRPC, protocolHTTP)
	}
	for _, signal := range []string{"TRACES", "METRICS"} {
		if protocol := getenv("OTEL_EXPORTER_OTLP_" + signal + "_PROTOCOL"); protocol != "" && protocol != resolved.protocol {
			return plan{}, fmt.Errorf("OTEL_EXPORTER_OTLP_%s_PROTOCOL %q differs from the protocol %q: one protocol serves both signals", signal, protocol, resolved.protocol)
		}
	}
	endpoint := strings.TrimSpace(s.Endpoint)
	if endpoint != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
			parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
			return plan{}, fmt.Errorf("endpoint %q must be an http or https URL without a query or fragment, such as https://collector.example.com:4318", endpoint)
		}
		endpoint = strings.TrimSuffix(endpoint, "/")
	}
	enabled := func(value *bool) bool { return value == nil || *value }
	general := getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != ""
	// The environment names the endpoint for the SDK to read, or the
	// section does; HTTP takes each signal's path after the base, as
	// OTEL_EXPORTER_OTLP_ENDPOINT does.
	target := func(signal, path string) (string, bool) {
		if general || getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") != "" {
			return "", true
		}
		if endpoint == "" {
			return "", false
		}
		if resolved.protocol == protocolHTTP {
			return endpoint + path, true
		}
		return endpoint, true
	}
	var on bool
	if resolved.traceEndpoint, on = target("TRACES", "/v1/traces"); on {
		resolved.traces = enabled(s.Traces.Enabled)
	}
	if resolved.metricEndpoint, on = target("METRICS", "/v1/metrics"); on {
		resolved.metrics = enabled(s.Metrics.Enabled)
	}
	if !enabled(s.Metrics.Enabled) {
		resolved.listen = ""
	}
	if resolved.listen != "" {
		if _, _, err := net.SplitHostPort(resolved.listen); err != nil {
			return plan{}, fmt.Errorf("metrics.prometheus.listen %q must be a host and port, such as 127.0.0.1:9464", resolved.listen)
		}
	}
	for _, name := range s.Metrics.Attributes {
		if !slices.Contains(optional, name) {
			return plan{}, fmt.Errorf("metrics.attributes: %q is not one of %s", name, strings.Join(optional, ", "))
		}
		if resolved.attributes[name] {
			return plan{}, fmt.Errorf("metrics.attributes: %q is named twice", name)
		}
		resolved.attributes[name] = true
	}
	return resolved, nil
}

// exporting is whether anything leaves the process.
func (p plan) exporting() bool { return p.traces || p.metrics || p.listen != "" }

// recording is whether metrics are recorded at all, for OTLP or scraping.
func (p plan) recording() bool { return p.metrics || p.listen != "" }

func cmpOr[T comparable](values ...T) T {
	var zero T
	for _, value := range values {
		if value != zero {
			return value
		}
	}
	return zero
}

// errOff is why export is off when nothing is configured.
var errOff = errors.New("no endpoint in extensions.otel or OTEL_EXPORTER_OTLP_ENDPOINT, and no metrics.prometheus.listen")
