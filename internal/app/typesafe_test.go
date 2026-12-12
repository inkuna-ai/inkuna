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

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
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
		// state is Jev's status in Settings once the check has run.
		state string
	}{
		{name: "no key", status: "missing", detail: "add TYPESAFE_API_KEY in Settings → Orchestrator", state: JevMissing},
		{name: "environment", environment: key, handler: accepting, status: "ready", detail: "TYPESAFE_API_KEY from environment; TypeSafe accepted it", state: JevActive},
		{name: "keychain", keychain: key, handler: accepting, status: "ready", detail: "TYPESAFE_API_KEY from keychain; TypeSafe accepted it", state: JevActive},
		{name: "rejected", keychain: key, handler: rejecting, status: "error", detail: "TypeSafe rejected TYPESAFE_API_KEY from keychain", state: JevRejected},
		{name: "unreachable", environment: key, status: "error", detail: "TypeSafe is unreachable with TYPESAFE_API_KEY from environment", state: JevUnreachable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(typesafe.EnvAPIKey, test.environment)
			service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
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
			view, err := service.Configuration()
			if err != nil {
				t.Fatal(err)
			}
			if view.Jev.State != test.state || (test.state == JevRejected || test.state == JevUnreachable) != (view.Jev.CheckedAt != nil) {
				t.Errorf("Settings shows Jev %+v, want %s", view.Jev, test.state)
			}
			if encoded, _ := json.Marshal(view); strings.Contains(string(encoded), key) {
				t.Error("the key is in the configuration view")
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
			service := workflowTestService(t, repositoryPath, &fakeruntime.Runtime{})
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

func TestJevStatusFollowsTheSettingsAndTheKey(t *testing.T) {
	floor := 0.8
	for _, test := range []struct {
		name             string
		environment      string
		keychain         string
		jevOff, orcOff   bool
		model            string
		minConfidence    *float64
		state            string
		source           secrets.Source
		wantModel        string
		wantFloor        float64
		detailMentioning string
	}{
		{name: "no key", state: JevMissing, wantModel: typesafe.DefaultModel, wantFloor: orchestrator.DefaultJevMinConfidence},
		{name: "keychain", keychain: "ts-keychain-key-0123456789", state: JevActive, source: secrets.SourceKeychain, wantModel: typesafe.DefaultModel, wantFloor: orchestrator.DefaultJevMinConfidence},
		{name: "environment", environment: "ts-environment-0123456789", keychain: "ts-keychain-key-0123456789", state: JevActive, source: secrets.SourceEnvironment, wantModel: typesafe.DefaultModel, wantFloor: orchestrator.DefaultJevMinConfidence},
		{name: "tuned", keychain: "ts-keychain-key-0123456789", model: "jev-1.15.0", minConfidence: &floor, state: JevActive, source: secrets.SourceKeychain, wantModel: "jev-1.15.0", wantFloor: 0.8},
		{name: "jev off", keychain: "ts-keychain-key-0123456789", jevOff: true, state: JevOff, source: secrets.SourceKeychain, wantModel: typesafe.DefaultModel, wantFloor: orchestrator.DefaultJevMinConfidence, detailMentioning: "Jev is turned off"},
		{name: "orchestrator off", orcOff: true, state: JevOff, wantModel: typesafe.DefaultModel, wantFloor: orchestrator.DefaultJevMinConfidence, detailMentioning: "the orchestrator is turned off"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(typesafe.EnvAPIKey, test.environment)
			store := secrets.NewMemory()
			if test.keychain != "" {
				if err := store.Set(typesafe.EnvAPIKey, test.keychain); err != nil {
					t.Fatal(err)
				}
			}
			configuration := config.Config{}
			configuration.Orchestrator.Runtime = domain.RuntimeCodex
			configuration.Orchestrator.Disabled = test.orcOff
			configuration.Orchestrator.Jev = config.JevConfig{Disabled: test.jevOff, Model: test.model, MinConfidence: test.minConfidence}
			status := JevStatus(configuration, secrets.NewResolver(store))
			if status.State != test.state || status.KeySource != test.source || status.Model != test.wantModel || status.MinConfidence != test.wantFloor ||
				status.Escalation != domain.RuntimeCodex || status.DefaultModel != typesafe.DefaultModel || !strings.Contains(status.Detail, test.detailMentioning) {
				t.Errorf("status %+v", status)
			}
		})
	}
}

func TestSaveTypeSafeKeyKeepsItOutOfInkunaYAMLAndChecksIt(t *testing.T) {
	const good, bad = "ts-good-key-0123456789", "ts-bad-key-0123456789"
	t.Setenv(typesafe.EnvAPIKey, "")
	service := workflowTestService(t, t.TempDir(), &fakeruntime.Runtime{})
	service.config.HealthTimeout = 10 * time.Second
	useFakeTypeSafe(t, service, func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+good {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(writer, `{"models":[]}`)
	})
	if _, err := service.SaveTypeSafeKey("  "); err == nil {
		t.Fatal("an empty key must be refused")
	}

	view, err := service.SaveTypeSafeKey(bad)
	if err != nil {
		t.Fatal(err)
	}
	if view.Jev.State != JevRejected || view.Jev.KeySource != secrets.SourceKeychain {
		t.Fatalf("a rejected key must show as rejected: %+v", view.Jev)
	}

	view, err = service.SaveTypeSafeKey(" " + good + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if view.Jev.State != JevActive || view.Jev.CheckedAt != nil {
		t.Fatalf("replacing the key must clear the old key's problem: %+v", view.Jev)
	}
	if stored, _ := service.secretStore.Get(typesafe.EnvAPIKey); stored != good {
		t.Fatalf("keychain holds %q", stored)
	}
	// Declared secrets reach every check a repository runs; Jev's key is for
	// planning alone.
	if slices.Contains(service.config.SecretNames(), typesafe.EnvAPIKey) {
		t.Fatal("the key must not be declared in inkuna.yaml")
	}
	if encoded, _ := json.Marshal(view); strings.Contains(string(encoded), good) {
		t.Fatal("the key is in the configuration view")
	}
}

func TestAPlanThatTypeSafeRejectsShowsInSettingsUntilJevAnswers(t *testing.T) {
	const key = "ts-planning-key-0123456789"
	t.Setenv(typesafe.EnvAPIKey, "")
	repositoryPath := t.TempDir()
	if err := runGit(repositoryPath, "init"); err != nil {
		t.Fatal(err)
	}
	if err := runGit(repositoryPath, "commit", "--allow-empty", "-m", "initial"); err != nil {
		t.Fatal(err)
	}
	service := workflowTestService(t, repositoryPath, &fakeruntime.Runtime{})
	if err := service.secretStore.Set(typesafe.EnvAPIKey, key); err != nil {
		t.Fatal(err)
	}
	rejecting, calls := true, 0
	answering := jevAnswers(t, &calls)
	useFakeTypeSafe(t, service, func(writer http.ResponseWriter, request *http.Request) {
		if rejecting {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		answering(writer, request)
	})
	plan := func() JevStatusView {
		t.Helper()
		if _, err := service.PlanWorkflow(WorkflowRequestView{ProjectID: "project", Objective: "Add the login page", Kind: domain.TaskImplementation}); err != nil {
			t.Fatal(err)
		}
		view, err := service.Configuration()
		if err != nil {
			t.Fatal(err)
		}
		return view.Jev
	}
	if status := plan(); status.State != JevRejected || !strings.Contains(status.Detail, "in planning") || status.CheckedAt == nil {
		t.Fatalf("a rejected key must show as rejected: %+v", status)
	}
	rejecting = false
	if status := plan(); status.State != JevActive || calls != 1 {
		t.Fatalf("an answer must clear the problem: %+v (calls %d)", status, calls)
	}
}
