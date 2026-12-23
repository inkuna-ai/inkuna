package app

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
)

// The check answers for a worker: it sees the key declared for the runtime,
// from the keychain, and not one in the user's shell.
func TestAntigravityStatusSeesTheKeyAWorkerWouldGet(t *testing.T) {
	const name = "GEMINI_API_KEY"
	t.Setenv(name, "from-the-shell")
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "agy"), "#!/bin/sh\n"+
		"if [ \"$1\" = --version ]; then echo 1.6.2; exit 0; fi\n"+
		"if [ \"$GEMINI_API_KEY\" = from-the-keychain ]; then echo 'Signed in via Gemini API key (GEMINI_API_KEY).'; exit 0; fi\n"+
		"echo \"Error: GEMINI_API_KEY is not set: $GEMINI_API_KEY\" >&2\nexit 1\n")
	store := secrets.NewMemory()
	service := &Service{
		config: config.Config{
			HealthTimeout: 10 * time.Second, File: config.File{Secrets: []config.SecretRef{{Name: name}}},
			Binaries: config.Binaries{Antigravity: binary}, Runtimes: []agentruntime.Spec{{Name: domain.RuntimeAntigravity, Binary: binary}},
			RuntimeSecrets: map[domain.Runtime][]string{domain.RuntimeAntigravity: {name}},
		},
		secrets: secrets.Resolver{Store: store, Environ: func(string) string { return "" }},
	}
	health := func() HealthCheck {
		for _, check := range Doctor(service) {
			if check.Name == "Antigravity CLI" {
				return check
			}
		}
		t.Fatal("doctor does not report Antigravity")
		return HealthCheck{}
	}
	if view := service.antigravityAuthenticationStatus(); view.Authenticated || strings.Contains(view.Detail, "from-the-shell") || !strings.Contains(view.Detail, name) {
		t.Fatalf("without the secret: %+v", view)
	}
	if check := health(); check.Status != "missing" || check.Action != "" || !strings.Contains(check.Detail, name) || strings.Contains(check.Detail, "agy login") {
		t.Fatalf("doctor without the secret: %+v", check)
	}
	if err := store.Set(name, "from-the-keychain"); err != nil {
		t.Fatal(err)
	}
	if view := service.antigravityAuthenticationStatus(); !view.Authenticated || !strings.Contains(view.Detail, "API key") {
		t.Fatalf("with the secret: %+v", view)
	}
	if check := health(); check.Status != "ready" || !strings.Contains(check.Detail, "1.6.2") {
		t.Fatalf("doctor with the secret: %+v", check)
	}
}

func TestAntigravitySignsInThroughItsOwnCLI(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	marker := filepath.Join(directory, "signed-in")
	binary := fakecli.Write(t, filepath.Join(directory, "agy"), "#!/bin/sh\n"+
		"if [ \"$*\" = login ]; then : > '"+marker+"'; exit 0; fi\n"+
		"if [ -f '"+marker+"' ]; then echo 'Signed in as ada@example.com (Google OAuth).'; exit 0; fi\n"+
		"echo 'Error: not signed in' >&2\nexit 1\n")
	service := processTestService(t, config.Config{
		AuthTimeout: 10 * time.Second, HealthTimeout: 10 * time.Second,
		Runtimes: []agentruntime.Spec{{Name: domain.RuntimeAntigravity, Binary: binary}},
	})
	if view := service.AuthenticationStatus().Antigravity; view.Authenticated || view.Detail != "Not authenticated through agy" {
		t.Fatalf("before: %+v", view)
	}
	view, err := AuthenticateAntigravityOf(t.Context(), service)
	if err != nil || !view.Authenticated || view.Account != "ada@example.com" || view.Provider != "antigravity" {
		t.Fatalf("after: %+v, %v", view, err)
	}
}
