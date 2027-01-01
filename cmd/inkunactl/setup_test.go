package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/prereq"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// setupAnswers are the wizard's answers in order, every one but the
// TypeSafe ones left at its default.
func setupAnswers(typesafeAnswers ...string) string {
	lines := []string{"", "", ""} // data directory, orchestrator runtime, model
	lines = append(lines, typesafeAnswers...)
	lines = append(lines, "", "", "", "") // tasks, notifications, repository, secret
	return strings.Join(lines, "\n") + "\n"
}

func TestSetupStoresAnOptionalTypeSafeKeyWithoutDeclaringIt(t *testing.T) {
	const key = "ts-wizard-key-0123456789"
	for _, test := range []struct {
		name     string
		stored   string
		answers  []string
		prompt   string
		want     string
		reported bool
	}{
		{name: "skipped", answers: []string{""}, prompt: "Add a TypeSafe API key"},
		{name: "declined", answers: []string{"no"}, prompt: "Add a TypeSafe API key"},
		{name: "added", answers: []string{"yes", key}, prompt: "console.typesafe.ai", want: key, reported: true},
		{name: "kept", stored: "ts-old-key-0123456789", answers: []string{""}, prompt: "is in the keychain. Replace it?", want: "ts-old-key-0123456789"},
		{name: "replaced", stored: "ts-old-key-0123456789", answers: []string{"y", key}, prompt: "Replace it?", want: key, reported: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir := t.TempDir()
			t.Setenv(config.EnvDataDir, dataDir)
			t.Setenv(config.EnvConfigFile, "")
			store := secrets.NewMemory()
			if test.stored != "" {
				if err := store.Set(typesafe.EnvAPIKey, test.stored); err != nil {
					t.Fatal(err)
				}
			}
			var stdout bytes.Buffer
			if err := runSetup(strings.NewReader(setupAnswers(test.answers...)), &stdout, store, noCLIs{}); err != nil {
				t.Fatalf("setup: %v\n%s", err, stdout.String())
			}
			if !strings.Contains(stdout.String(), test.prompt) {
				t.Errorf("the wizard must ask %q:\n%s", test.prompt, stdout.String())
			}
			if stored, _ := store.Get(typesafe.EnvAPIKey); stored != test.want {
				t.Errorf("keychain holds %q, want %q", stored, test.want)
			}
			if reported := strings.Contains(stdout.String(), "Stored "+typesafe.EnvAPIKey); reported != test.reported {
				t.Errorf("reported storing the key: %v\n%s", reported, stdout.String())
			}
			if strings.Contains(stdout.String(), key) {
				t.Error("the wizard echoed the key")
			}
			file, exists, err := config.ReadFile(config.DefaultPath(dataDir))
			if err != nil || !exists {
				t.Fatalf("inkuna.yaml: exists=%v err=%v", exists, err)
			}
			// Declared secrets reach every check a repository runs.
			if slices.Contains(file.SecretNames(), typesafe.EnvAPIKey) {
				t.Error("the key must not be declared in inkuna.yaml")
			}
		})
	}
}

// noCLIs is a machine with no program Inkuna looks for; codexOnly has Codex,
// signed in.
type noCLIs struct{}

func (noCLIs) LookPath(string) (string, error) { return "", errors.New("not found") }
func (noCLIs) Output(context.Context, string, ...string) ([]byte, error) {
	return nil, errors.New("not found")
}

type codexOnly struct{}

func (codexOnly) LookPath(name string) (string, error) {
	if name == "codex" {
		return name, nil
	}
	return "", errors.New("not found")
}
func (codexOnly) Output(context.Context, string, ...string) ([]byte, error) {
	return []byte("codex 1.2.3"), nil
}

func TestSetupOffersARuntimeThatIsSignedIn(t *testing.T) {
	for _, test := range []struct {
		name                 string
		probe                prereq.Probe
		orchestrator, worker string
		wantOrchestrator     domain.Runtime
		wantWorker           domain.Runtime
		says                 string
	}{
		{name: "automatic", probe: codexOnly{}, wantWorker: domain.RuntimeCodex, says: "Default worker runtime for repository [codex]"},
		{name: "none signed in", probe: noCLIs{}, says: "No provider CLI is installed."},
		{name: "none signed in, one named", probe: noCLIs{}, worker: "copilot", wantWorker: domain.RuntimeCopilot},
		{name: "one set", probe: codexOnly{}, orchestrator: "claude", wantOrchestrator: domain.RuntimeClaude, wantWorker: domain.RuntimeClaude},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir := t.TempDir()
			t.Setenv(config.EnvDataDir, dataDir)
			t.Setenv(config.EnvConfigFile, "")
			t.Setenv(config.EnvOrchestratorRuntime, "")
			answers := []string{"", test.orchestrator, "", "", "", "", filepath.Join(t.TempDir(), "repository"), "", test.worker, "", ""}
			var stdout bytes.Buffer
			if err := runSetup(strings.NewReader(strings.Join(answers, "\n")+"\n"), &stdout, secrets.NewMemory(), test.probe); err != nil {
				t.Fatalf("setup: %v\n%s", err, stdout.String())
			}
			file, _, err := config.ReadFile(config.DefaultPath(dataDir))
			if err != nil {
				t.Fatal(err)
			}
			if len(file.Repositories) != 1 || file.Orchestrator.Runtime != test.wantOrchestrator || file.Repositories[0].DefaultRuntime != test.wantWorker {
				t.Fatalf("wrote orchestrator %q and %+v", file.Orchestrator.Runtime, file.Repositories)
			}
			if !strings.Contains(stdout.String(), test.says) {
				t.Errorf("the wizard must say %q:\n%s", test.says, stdout.String())
			}
		})
	}
}

func TestConfigShowsJevWithoutTheKey(t *testing.T) {
	const key = "ts-config-key-0123456789"
	t.Setenv(config.EnvDataDir, t.TempDir())
	t.Setenv(config.EnvConfigFile, "")
	t.Setenv(typesafe.EnvAPIKey, "")
	store := secrets.NewMemory()
	if err := store.Set(typesafe.EnvAPIKey, key); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	if err := runConfig(&stdout, store); err != nil {
		t.Fatal(err)
	}
	var shown struct {
		Jev struct {
			State     string `json:"state"`
			KeySource string `json:"keySource"`
			Model     string `json:"model"`
		} `json:"jev"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.Jev.State != "active" || shown.Jev.KeySource != "keychain" || shown.Jev.Model != typesafe.DefaultModel {
		t.Errorf("jev = %+v", shown.Jev)
	}
	if strings.Contains(stdout.String(), key) {
		t.Error("config printed the key")
	}
}
