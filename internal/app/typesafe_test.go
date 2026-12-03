package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// useFakeTypeSafe points the service's TypeSafe client at a TLS server.
func useFakeTypeSafe(t *testing.T, service *Service, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	service.newTypeSafe = func(key string) (*typesafe.Client, error) {
		return typesafe.NewWithBaseURL(key, server.URL, server.Client())
	}
}

func TestDoctorReportsJevKeySourceAndWhetherTypeSafeAcceptsIt(t *testing.T) {
	const key = "ts-doctor-key-0123456789"
	accepting := func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/models" || request.Header.Get("Authorization") != "Bearer "+key {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(writer, `{"models":[{"name":"jev-latest","description":"General-purpose system one model.","release_date":"2026-09-15"}]}`)
	}
	rejecting := func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(writer, `{"detail":"Invalid API key"}`)
	}
	for _, test := range []struct {
		name, environment, keychain string
		handler                     http.HandlerFunc
		status, detail              string
	}{
		{name: "no key", status: "missing", detail: "store TYPESAFE_API_KEY in the keychain or environment"},
		{name: "environment", environment: key, handler: accepting, status: "ready", detail: "TYPESAFE_API_KEY from environment; TypeSafe accepted it"},
		{name: "keychain", keychain: key, handler: accepting, status: "ready", detail: "TYPESAFE_API_KEY from keychain; TypeSafe accepted it"},
		{name: "rejected", keychain: key, handler: rejecting, status: "error", detail: "TypeSafe rejected TYPESAFE_API_KEY from keychain"},
		{name: "unreachable", environment: key, status: "error", detail: "TypeSafe is unreachable with TYPESAFE_API_KEY from environment"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(typesafe.EnvAPIKey, test.environment)
			service := workflowTestService(t, t.TempDir(), &workflowRuntime{})
			service.config.HealthTimeout = 10 * time.Second
			if test.keychain != "" {
				if err := service.secretStore.Set(typesafe.EnvAPIKey, test.keychain); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			handler := test.handler
			if handler == nil {
				handler = func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusServiceUnavailable) }
			}
			useFakeTypeSafe(t, service, func(writer http.ResponseWriter, request *http.Request) {
				calls++
				handler(writer, request)
			})
			check, ok := healthOf(service, "Jev (TypeSafe)")
			if !ok || check.Status != test.status || !strings.Contains(check.Detail, test.detail) || check.Required {
				t.Errorf("check %+v, want %s containing %q", check, test.status, test.detail)
			}
			if strings.Contains(check.Detail, key) {
				t.Errorf("the key is in the check: %q", check.Detail)
			}
			if test.name == "no key" && calls != 0 {
				t.Errorf("TypeSafe was called %d times without a key", calls)
			}
		})
	}
}
