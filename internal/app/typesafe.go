package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
)

// jevRuntime names TypeSafe where a usage record names a runtime: Jev runs
// behind TypeSafe's API, not a CLI.
const jevRuntime domain.Runtime = "typesafe"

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

// jevStaffer is Jev for a plan, or nil when Jev does not run: when the
// orchestrator or Jev is turned off, or no TypeSafe key resolves. A key
// that cannot be read leaves planning as it was and says why in the note.
func (service *Service) jevStaffer() (*orchestrator.Jev, string) {
	settings := service.config.Orchestrator
	if settings.Disabled || settings.Jev.Disabled {
		return nil, ""
	}
	key, _, err := service.secrets.Resolve(typesafe.EnvAPIKey)
	if err != nil {
		return nil, "Jev was not used: " + typesafe.EnvAPIKey + " could not be read: " + err.Error()
	}
	if key == "" {
		return nil, ""
	}
	client, err := service.typesafeClient(key)
	if err != nil {
		return nil, "Jev was not used: " + err.Error()
	}
	floor := orchestrator.DefaultJevMinConfidence
	if settings.Jev.MinConfidence != nil {
		floor = *settings.Jev.MinConfidence
	}
	return &orchestrator.Jev{Client: client, Model: settings.Jev.Model, MinConfidence: floor}, ""
}

// recordJevCall records the Jev call that staffed a plan beside the LLM's
// planning calls, priced by the model that answered. It holds the call's
// size, not the state sent.
func (service *Service) recordJevCall(ctx context.Context, origin storage.UsageOrigin, taskID, runID string, call *orchestrator.JevCall) []string {
	if call == nil {
		return nil
	}
	record := domain.UsageRecord{
		TaskID: taskID, StepID: "jev", CallID: runID + "-jev", Turn: 1, Kind: domain.CallOrchestrator, Agent: agent.Orchestrator,
		Runtime: jevRuntime, Model: call.Model, ModelUsed: call.Model, Usage: call.Usage, Sections: call.Sections, Outcome: call.Outcome,
		StartedAt: call.StartedAt, FinishedAt: call.FinishedAt,
	}
	record.Cost = service.pricing().Cost("", record.ModelName(), record.Usage)
	if _, err := service.store.RecordUsageFor(context.WithoutCancel(ctx), record, origin); err != nil {
		return []string{"The Jev call's usage was not recorded: " + err.Error()}
	}
	return nil
}
