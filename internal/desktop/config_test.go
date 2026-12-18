package desktop

import (
	"slices"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/secrets"
)

func secretStatus(statuses []secrets.Status, name string) (secrets.Status, bool) {
	index := slices.IndexFunc(statuses, func(status secrets.Status) bool { return status.Name == name })
	if index < 0 {
		return secrets.Status{}, false
	}
	return statuses[index], true
}

// Secrets change through *Local and the settings form reads the result as
// the configuration document; no value comes back.
func TestSecretsAndSettingsGoThroughTheAdapter(t *testing.T) {
	t.Parallel()
	_, adapter, _ := attached(t)
	if _, err := as[app.ConfigurationView](t)(adapter.Configuration()); err != nil {
		t.Fatal(err)
	}
	view, err := as[app.ConfigurationView](t)(adapter.SaveSecret("ANTHROPIC_API_KEY", "sk-ant-test"))
	if err != nil {
		t.Fatal(err)
	}
	if status, ok := secretStatus(view.Secrets, "ANTHROPIC_API_KEY"); !ok || !status.Available {
		t.Fatalf("the saved secret's status = %+v, want it available", view.Secrets)
	}
	if _, err := as[app.ConfigurationView](t)(adapter.SaveSecret("bad name", "x")); err == nil {
		t.Fatal("a secret with an invalid name was saved")
	}
	view, err = as[app.ConfigurationView](t)(adapter.DeleteSecret("ANTHROPIC_API_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	if status, ok := secretStatus(view.Secrets, "ANTHROPIC_API_KEY"); !ok || status.Available {
		t.Fatalf("the deleted secret's status = %+v, want it declared and unavailable", view.Secrets)
	}
	view, err = as[app.ConfigurationView](t)(adapter.RemoveSecretDeclaration("ANTHROPIC_API_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := secretStatus(view.Secrets, "ANTHROPIC_API_KEY"); ok {
		t.Fatalf("a secret no longer declared is listed: %+v", view.Secrets)
	}
	if _, err := as[app.ConfigurationView](t)(adapter.SaveConfiguration(`{"version":1,"apiKeys":{"x":"y"}}`)); err == nil {
		t.Fatal("a configuration with unknown fields was saved")
	}
	if problems, err := adapter.ValidateConfiguration(`{"version":1}`); err != nil {
		t.Fatalf("validating a configuration = %+v %v", problems, err)
	}
}
