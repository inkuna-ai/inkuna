package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/orchestrator"
	"github.com/inkuna-ai/inkuna/internal/secrets"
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
// runtime lists. What TypeSafe answers becomes Jev's status in Settings.
func (service *Service) jevHealth() HealthCheck {
	check := HealthCheck{Name: "Jev (TypeSafe)", Required: false}
	key, source, err := service.secrets.Resolve(typesafe.EnvAPIKey)
	if err != nil {
		check.Status, check.Detail = "error", typesafe.EnvAPIKey+" could not be read: "+err.Error()
		return check
	}
	if key == "" {
		check.Status, check.Action = "missing", HealthSetup
		check.Detail = "add " + typesafe.EnvAPIKey + " in Settings → Orchestrator, or set it in the environment, to use Jev, TypeSafe's judgment model"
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
	_, err = client.Models(ctx)
	service.noteJevAnswer(keyDigest(key), "the doctor check", err)
	switch {
	case err == nil:
		check.Status, check.Detail = "ready", from+"; TypeSafe accepted it"
	case errors.Is(err, typesafe.ErrUnauthorized):
		check.Status, check.Action = "error", HealthSetup
		check.Detail = "TypeSafe rejected " + from + "; replace it with a key from console.typesafe.ai"
	default:
		check.Status, check.Detail = "error", "TypeSafe is unreachable with "+from+": "+err.Error()
	}
	return check
}

// jevStaffer is Jev for a plan, or nil when Jev does not run: when the
// orchestrator or Jev is turned off, or no TypeSafe key resolves. It also
// returns the key's digest, so what TypeSafe answers is remembered for that
// key. A key that cannot be read leaves planning as it was and says why in
// the note.
func (service *Service) jevStaffer() (*orchestrator.Jev, string, string) {
	settings := service.config.Orchestrator
	if settings.Disabled || settings.Jev.Disabled {
		return nil, "", ""
	}
	key, _, err := service.secrets.Resolve(typesafe.EnvAPIKey)
	if err != nil {
		return nil, "", "Jev was not used: " + typesafe.EnvAPIKey + " could not be read: " + err.Error()
	}
	if key == "" {
		return nil, "", ""
	}
	client, err := service.typesafeClient(key)
	if err != nil {
		return nil, "", "Jev was not used: " + err.Error()
	}
	floor := orchestrator.DefaultJevMinConfidence
	if settings.Jev.MinConfidence != nil {
		floor = *settings.Jev.MinConfidence
	}
	return &orchestrator.Jev{Client: client, Model: settings.Jev.Model, MinConfidence: floor, Clock: service.clock}, keyDigest(key), ""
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
		Confidence: confidenceOf(call.Confidence, call.Usage), StartedAt: call.StartedAt, FinishedAt: call.FinishedAt,
	}
	record.Cost, record.CallKey = service.pricing().Cost("", record.ModelName(), record.Usage), planningKey(service, record)
	if _, err := service.store.RecordUsageFor(context.WithoutCancel(ctx), record, origin); err != nil {
		return []string{"The Jev call's usage was not recorded: " + err.Error()}
	}
	return nil
}

// Jev's states, as Settings and inkunactl config name them.
const (
	// JevActive: Jev staffs first, and the LLM orchestrator gets the rest.
	JevActive = "active"
	// JevOff: Jev or the whole orchestrator is turned off.
	JevOff = "off"
	// JevMissing: no TypeSafe key resolves.
	JevMissing = "missing"
	// JevUnreadable: the keychain would not give the key.
	JevUnreadable = "unreadable"
	// JevRejected: TypeSafe refused the key the last time it was asked.
	JevRejected = "rejected"
	// JevUnreachable: TypeSafe could not be reached or failed the last time.
	JevUnreachable = "unreachable"
	// JevRefused: TypeSafe refused the last request for another reason,
	// such as a model it does not have.
	JevRefused = "refused"
)

// JevStatusView says whether Jev staffs plans and, when it does not, why.
// It names where the key comes from, never the key.
type JevStatusView struct {
	State string `json:"state"`
	// Detail says why Jev is off, or what TypeSafe answered and where.
	Detail string `json:"detail,omitempty"`
	// KeySource is where TYPESAFE_API_KEY resolves from: environment or
	// keychain, or empty without one.
	KeySource secrets.Source `json:"keySource,omitempty"`
	// Model and MinConfidence are what a plan asks with, and the defaults
	// what an empty field leaves them at.
	Model                string  `json:"model"`
	MinConfidence        float64 `json:"minConfidence"`
	DefaultModel         string  `json:"defaultModel"`
	DefaultMinConfidence float64 `json:"defaultMinConfidence"`
	// Escalation is the runtime of the LLM orchestrator, which staffs the
	// stages Jev is unsure about; empty when it is each project's own.
	Escalation domain.Runtime `json:"escalation"`
	// CheckedAt is when TypeSafe gave the answer Detail describes, for a
	// rejected, unreachable, or refused state.
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// JevStatus is Jev's status from the configuration and the key alone,
// without asking TypeSafe: Jev is active whenever it is on and a key
// resolves.
func JevStatus(configuration config.Config, resolver secrets.Resolver) JevStatusView {
	settings := configuration.Orchestrator
	status := JevStatusView{
		State: JevActive, Model: settings.Jev.Model, MinConfidence: orchestrator.DefaultJevMinConfidence,
		DefaultModel: typesafe.DefaultModel, DefaultMinConfidence: orchestrator.DefaultJevMinConfidence,
		Escalation: settings.Runtime,
	}
	if status.Model == "" {
		status.Model = typesafe.DefaultModel
	}
	if settings.Jev.MinConfidence != nil {
		status.MinConfidence = *settings.Jev.MinConfidence
	}
	key, source, err := resolver.Resolve(typesafe.EnvAPIKey)
	if err == nil && key != "" {
		status.KeySource = source
	}
	switch {
	case settings.Disabled:
		status.State, status.Detail = JevOff, "the orchestrator is turned off, so every stage is staffed deterministically"
	case settings.Jev.Disabled:
		status.State, status.Detail = JevOff, "Jev is turned off; the orchestrator staffs every stage"
		if variable := overridingVariable("orchestrator.jev.disabled"); variable != "" {
			status.Detail = "Jev is turned off by $" + variable + "; the orchestrator staffs every stage"
		}
	case err != nil:
		status.State, status.Detail = JevUnreadable, typesafe.EnvAPIKey+" could not be read: "+err.Error()
	case key == "":
		status.State = JevMissing
	}
	return status
}

// overridingVariable names the environment variable overriding a field, if
// one is.
func overridingVariable(field string) string {
	for _, override := range config.Overrides() {
		if override.Field == field {
			return override.Variable
		}
	}
	return ""
}

// jevStatus is Jev's status with the last problem TypeSafe had with the key
// in use, from the doctor check or a plan.
func (service *Service) jevStatus() JevStatusView {
	status := JevStatus(service.config, service.secrets)
	if status.State != JevActive {
		return status
	}
	key, _, _ := service.secrets.Resolve(typesafe.EnvAPIKey)
	service.jevMu.Lock()
	trouble := service.jevTrouble
	service.jevMu.Unlock()
	// A problem with a key since replaced says nothing about this one.
	if trouble != nil && trouble.digest == keyDigest(key) {
		at := trouble.at
		status.State, status.Detail, status.CheckedAt = trouble.state, trouble.detail, &at
	}
	return status
}

// jevTrouble is a problem TypeSafe had with one key.
type jevTrouble struct {
	// digest identifies the key without keeping it a second time.
	digest        string
	state, detail string
	at            time.Time
}

// noteJevAnswer remembers how TypeSafe last answered for a key: an answer
// clears a problem, a failure replaces it. A cancelled call says nothing
// about TypeSafe, so it changes nothing. from says who asked.
func (service *Service) noteJevAnswer(digest, from string, err error) {
	if digest == "" || errors.Is(err, context.Canceled) {
		return
	}
	service.jevMu.Lock()
	defer service.jevMu.Unlock()
	if err == nil {
		if service.jevTrouble != nil && service.jevTrouble.digest == digest {
			service.jevTrouble = nil
		}
		return
	}
	trouble := &jevTrouble{digest: digest, state: JevUnreachable, at: service.now()}
	var failure *typesafe.APIError
	switch {
	case errors.Is(err, typesafe.ErrUnauthorized):
		trouble.state = JevRejected
		trouble.detail = "TypeSafe rejected the key in " + from + "; replace it with a key from console.typesafe.ai"
	case errors.As(err, &failure) && failure.Status >= 400 && failure.Status < 500 && failure.Status != http.StatusTooManyRequests:
		trouble.state = JevRefused
		trouble.detail = "TypeSafe refused the request in " + from + ": " + err.Error()
	default:
		trouble.detail = "TypeSafe could not be reached in " + from + ": " + err.Error()
	}
	service.jevTrouble = trouble
}

// keyDigest identifies a key without keeping a second copy of it.
func keyDigest(key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// SaveTypeSafeKeyOf stores TYPESAFE_API_KEY in the keychain for Jev and asks
// TypeSafe whether it accepts it, so Settings shows the answer at once. The
// key is not declared in inkuna.yaml: every check a repository runs gets
// the declared secrets, and this key is for planning alone. The value is
// never logged or returned.
func SaveTypeSafeKeyOf(_ context.Context, service *Service, value string) (ConfigurationView, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return ConfigurationView{}, errors.New("paste a TypeSafe API key from console.typesafe.ai")
	}
	if service.secretStore == nil {
		return ConfigurationView{}, errors.New("secret store is unavailable")
	}
	if err := service.secretStore.Set(typesafe.EnvAPIKey, value); err != nil {
		return ConfigurationView{}, fmt.Errorf("store %s: %w", typesafe.EnvAPIKey, err)
	}
	service.jevHealth()
	return service.configurationView(), nil
}
