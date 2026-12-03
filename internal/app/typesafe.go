package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// typesafeClient is TypeSafe's client for a key. Each attempt carries its own
// timeout, so the HTTP client sets none.
func (service *Service) typesafeClient(key string) (*typesafe.Client, error) {
	if service.newTypeSafe != nil {
		return service.newTypeSafe(key)
	}
	return typesafe.New(key, &http.Client{})
}

// jevHealth reports whether a TypeSafe key is available, where it comes from,
// and whether TypeSafe accepts it. Listing the models checks the key without
// paying for an evaluation. The key is resolved like any secret but needs no
// declaration, and it never reaches a worker: workers get only the secrets a
// runtime lists.
func (service *Service) jevHealth() HealthCheck {
	check := HealthCheck{Name: "Jev (TypeSafe)", Required: false}
	key, source, err := service.secrets.Resolve(typesafe.EnvAPIKey)
	if err != nil {
		check.Status, check.Detail = "error", typesafe.EnvAPIKey+" could not be read: "+err.Error()
		return check
	}
	if key == "" {
		check.Status = "missing"
		check.Detail = "store " + typesafe.EnvAPIKey + " in the keychain or environment to use Jev, TypeSafe's judgment model"
		return check
	}
	from := typesafe.EnvAPIKey + " from " + string(source)
	client, err := service.typesafeClient(key)
	if err != nil {
		check.Status, check.Detail = "error", from+": "+err.Error()
		return check
	}
	ctx, cancel := context.WithTimeout(service.context(), service.config.HealthTimeout)
	defer cancel()
	switch _, err := client.Models(ctx); {
	case err == nil:
		check.Status, check.Detail = "ready", from+"; TypeSafe accepted it"
	case errors.Is(err, typesafe.ErrUnauthorized):
		check.Status, check.Detail = "error", "TypeSafe rejected "+from+"; replace it with a key from console.typesafe.ai"
	default:
		check.Status, check.Detail = "error", "TypeSafe is unreachable with "+from+": "+err.Error()
	}
	return check
}
