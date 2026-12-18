package engine

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/secrets"
)

// A secret is saved and forgotten through *Local, and a request cancelled
// before it starts saves nothing.
func TestSecretsAreKeptThroughLocal(t *testing.T) {
	t.Parallel()
	offline, local := offlineEngine(t)
	ctx := context.Background()
	available := func(name string) (bool, bool) {
		view, err := app.ConfigurationOf(ctx, offline.Service)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(view.Secrets, func(status secrets.Status) bool { return status.Name == name })
		if index < 0 {
			return false, false
		}
		return view.Secrets[index].Available, true
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := local.SaveSecret(cancelled, "ANTHROPIC_API_KEY", "sk-ant-test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("saving a secret under a cancelled request = %v, want context.Canceled", err)
	}
	if set, _ := available("ANTHROPIC_API_KEY"); set {
		t.Fatal("a secret was saved under a cancelled request")
	}
	if err := local.SaveSecret(ctx, "ANTHROPIC_API_KEY", "sk-ant-test"); err != nil {
		t.Fatal(err)
	}
	if set, declared := available("ANTHROPIC_API_KEY"); !set || !declared {
		t.Fatal("the saved secret is not available")
	}
	if err := local.DeleteSecret(ctx, "ANTHROPIC_API_KEY"); err != nil {
		t.Fatal(err)
	}
	if set, declared := available("ANTHROPIC_API_KEY"); set || !declared {
		t.Fatalf("after deleting its value the secret is set %v, declared %v; want declared only", set, declared)
	}
	if err := local.RemoveSecretDeclaration(ctx, "ANTHROPIC_API_KEY"); err != nil {
		t.Fatal(err)
	}
	if _, declared := available("ANTHROPIC_API_KEY"); declared {
		t.Fatal("a secret no longer declared is listed")
	}
	var refusal *Refusal
	if err := local.SaveSecret(ctx, "bad name", "x"); err == nil || errors.As(err, &refusal) && refusal.Reason == "" {
		t.Fatalf("a secret with an invalid name = %v, want refused", err)
	}
}
