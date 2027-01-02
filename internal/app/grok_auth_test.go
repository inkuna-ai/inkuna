package app

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/grok"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
)

// The check answers for a worker: it sees the XAI_API_KEY declared for the
// runtime, from the keychain, and not one in the user's shell.
func TestGrokStatusSeesTheKeyAWorkerWouldGet(t *testing.T) {
	const name = grok.APIKeyEnv
	t.Setenv(name, "from-the-shell")
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "grok"), "#!/bin/sh\n"+
		"if [ \"$1\" = version ]; then echo 'grok 2.0.31 (6601fc1d2a9d, public 1.0.122) [unified]'; exit 0; fi\n"+
		"printf '%s\\n' '{\"status\":\"unauthenticated\",\"isAuthenticated\":false,\"message\":\"Not logged in\"}'\n")
	store := secrets.NewMemory()
	service := &Service{
		config: config.Config{
			HealthTimeout: 10 * time.Second, File: config.File{Secrets: []config.SecretRef{{Name: name}}},
			Binaries: config.Binaries{Grok: binary}, Runtimes: []agentruntime.Spec{{Name: domain.RuntimeGrok, Binary: binary}},
			RuntimeSecrets: map[domain.Runtime][]string{domain.RuntimeGrok: {name}},
		},
		secrets: secrets.Resolver{Store: store, Environ: func(string) string { return "" }},
	}
	health := func() HealthCheck {
		for _, check := range Doctor(service) {
			if check.Name == "Grok Build" {
				return check
			}
		}
		t.Fatal("doctor does not report Grok Build")
		return HealthCheck{}
	}
	if view := service.grokAuthenticationStatus(); view.Authenticated || strings.Contains(view.Detail, "from-the-shell") || view.Detail != "Not authenticated through grok 2.0.31" {
		t.Fatalf("without the secret: %+v", view)
	}
	if check := health(); check.Status != "missing" || check.Action != HealthConnections || !strings.Contains(check.Detail, "grok login") {
		t.Fatalf("doctor without the secret: %+v", check)
	}
	if err := store.Set(name, "from-the-keychain"); err != nil {
		t.Fatal(err)
	}
	if view := service.grokAuthenticationStatus(); !view.Authenticated || view.Detail != "Using XAI_API_KEY through grok 2.0.31" {
		t.Fatalf("with the secret: %+v", view)
	}
	if check := health(); check.Status != "ready" || !strings.Contains(check.Detail, "2.0.31") {
		t.Fatalf("doctor with the secret: %+v", check)
	}
}

func TestGrokSignsInThroughItsOwnCLI(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	marker := filepath.Join(directory, "signed-in")
	binary := fakecli.Write(t, filepath.Join(directory, "grok"), "#!/bin/sh\n"+
		"if [ \"$1\" = version ]; then echo 'grok 2.0.31 (6601fc1d2a9d, public 1.0.122) [unified]'; exit 0; fi\n"+
		"if [ \"$*\" = login ]; then : > '"+marker+"'; exit 0; fi\n"+
		"if [ -f '"+marker+"' ]; then printf '%s\\n' '{\"status\":\"authenticated\",\"isAuthenticated\":true,\"userInfo\":{\"email\":\"ada@example.com\"}}'; exit 0; fi\n"+
		"printf '%s\\n' '{\"status\":\"unauthenticated\",\"isAuthenticated\":false,\"message\":\"Not logged in\"}'\n")
	service := processTestService(t, config.Config{
		AuthTimeout: 10 * time.Second, HealthTimeout: 10 * time.Second,
		Runtimes: []agentruntime.Spec{{Name: domain.RuntimeGrok, Binary: binary}},
	})
	if view := service.AuthenticationStatus().Grok; view.Authenticated || view.Detail != "Not authenticated through grok 2.0.31" {
		t.Fatalf("before: %+v", view)
	}
	view, err := AuthenticateGrokOf(t.Context(), service)
	if err != nil || !view.Authenticated || view.Account != "ada@example.com" || view.Provider != "grok" || view.Detail != "Authenticated through grok 2.0.31" {
		t.Fatalf("after: %+v, %v", view, err)
	}
}

func TestGrokStatusReportsNotInstalledAndUnsupportedPlatform(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing-grok")
	service := processTestService(t, config.Config{
		AuthTimeout: 10 * time.Second, HealthTimeout: 10 * time.Second,
		Runtimes: []agentruntime.Spec{{Name: domain.RuntimeGrok, Binary: missing}},
	})
	view := service.grokAuthenticationStatus()
	if view.Authenticated || !strings.Contains(view.Detail, "not installed") || !strings.Contains(view.Detail, "https://x.ai/cli/install.") {
		t.Fatalf("missing grok view = %+v", view)
	}

	service.grokPlatformCheck = func() error {
		return grok.UnsupportedPlatformError{Reason: "Grok Build does not support Linux with musl libc (such as Alpine); it requires glibc 2.28 or later"}
	}
	unsupported := service.grokAuthenticationStatus()
	if unsupported.Authenticated || !strings.Contains(unsupported.Detail, "musl libc") {
		t.Fatalf("unsupported view = %+v", unsupported)
	}
	if _, err := AuthenticateGrokOf(t.Context(), service); err == nil || !strings.Contains(err.Error(), "musl libc") {
		t.Fatalf("AuthenticateGrokOf on unsupported platform = %v", err)
	}
}
