package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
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

// jevAnswers answers every question of an evaluation: the first option of
// a choice, level 4 of a score, and 0.9 for a noul.
func jevAnswers(t *testing.T, calls *int) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/systemone" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		*calls++
		var body struct {
			Questions map[string]struct {
				Type     typesafe.Type   `json:"type"`
				Criteria json.RawMessage `json:"criteria"`
			} `json:"questions"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		answers := map[string]any{}
		for name, question := range body.Questions {
			switch question.Type {
			case typesafe.TypeChoice:
				decoder := json.NewDecoder(bytes.NewReader(question.Criteria))
				_, _ = decoder.Token()
				first, _ := decoder.Token()
				answers[name] = map[string]any{"type": "choice", "choice": first, "confidence": 0.9, "probabilities": map[string]float64{first.(string): 0.9}}
			case typesafe.TypeScore:
				answers[name] = map[string]any{"type": "score", "score": 4.0, "confidence": 0.8, "probabilities": map[string]float64{"4": 0.8}}
			case typesafe.TypeNoul:
				answers[name] = map[string]any{"type": "noul", "noul": 0.9}
			}
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"model": "jev-1.14.0", "answers": answers, "usage": map[string]int{"input_tokens": 1362, "output_tokens": 0}})
	}
}

func TestPlanningAsksJevOnlyWithAKeyAndJevOn(t *testing.T) {
	const key = "ts-planning-key-0123456789"
	for _, test := range []struct {
		name           string
		key            bool
		jevOff, orcOff bool
		asked          bool
	}{
		{name: "key", key: true, asked: true},
		{name: "no key"},
		{name: "jev disabled", key: true, jevOff: true},
		{name: "orchestrator disabled", key: true, orcOff: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(typesafe.EnvAPIKey, "")
			repositoryPath := t.TempDir()
			if err := runGit(repositoryPath, "init"); err != nil {
				t.Fatal(err)
			}
			if err := runGit(repositoryPath, "commit", "--allow-empty", "-m", "initial"); err != nil {
				t.Fatal(err)
			}
			service := workflowTestService(t, repositoryPath, &workflowRuntime{})
			service.config.Orchestrator.Disabled, service.config.Orchestrator.Jev.Disabled = test.orcOff, test.jevOff
			if test.key {
				if err := service.secretStore.Set(typesafe.EnvAPIKey, key); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			useFakeTypeSafe(t, service, jevAnswers(t, &calls))
			plan, err := service.PlanWorkflow(WorkflowRequestView{ProjectID: "project", Objective: "Add the login page", Kind: domain.TaskImplementation})
			if err != nil {
				t.Fatal(err)
			}
			if !test.asked {
				if calls != 0 || slices.ContainsFunc(plan.Usage, func(record domain.UsageRecord) bool { return record.StepID == "jev" }) {
					t.Fatalf("Jev must not be asked: calls=%d usage=%+v", calls, plan.Usage)
				}
				return
			}
			if calls != 1 || !plan.Orchestrated || !slices.Contains(plan.Notes, "Staffed 1 agent stage: Jev 1.") {
				t.Fatalf("Jev must staff the plan: calls=%d notes=%v", calls, plan.Notes)
			}
			index := slices.IndexFunc(plan.Usage, func(record domain.UsageRecord) bool { return record.StepID == "jev" })
			if index < 0 {
				t.Fatalf("the Jev call must be recorded with the planning calls: %+v", plan.Usage)
			}
			record := plan.Usage[index]
			if record.Runtime != "typesafe" || record.ModelUsed != "jev-1.14.0" || record.Usage.InputTokens != 1362 || record.Cost.Source != domain.CostEstimated || record.PromptBytes == 0 {
				t.Fatalf("record = %+v", record)
			}
			if !slices.ContainsFunc(plan.Events, func(event domain.RunEvent) bool { return strings.HasPrefix(event.Summary, "Jev staffing completed") }) {
				t.Fatalf("the Jev call must join the planning events: %+v", plan.Events)
			}
			for _, event := range plan.Events {
				if strings.Contains(event.Summary, key) {
					t.Fatal("the key must not reach the planning events")
				}
			}
		})
	}
}
