package app

import (
	"context"

	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/prereq"
)

// RuntimeChoice is the default runtime a new project takes.
type RuntimeChoice struct {
	// Runtime is empty when no provider CLI is signed in.
	Runtime domain.Runtime `json:"runtime"`
	// Help says how to sign in, when Runtime is empty.
	Help string `json:"help,omitempty"`
}

// RuntimeChoiceOf is the default runtime a project connected now takes when
// the person chooses none: the orchestrator's when one is set, else a
// provider CLI that is signed in. It runs each CLI's status command.
func RuntimeChoiceOf(ctx context.Context, service *Service) (RuntimeChoice, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	if err := service.ready(); err != nil {
		return RuntimeChoice{}, err
	}
	service.configMu.RLock()
	configuration := service.config
	service.configMu.RUnlock()
	return service.chooseRuntime(ctx, configuration), nil
}

// chooseRuntime takes the configuration rather than reading it, since a
// caller may hold configMu.
func (service *Service) chooseRuntime(ctx context.Context, configuration config.Config) RuntimeChoice {
	if configuration.Orchestrator.Runtime != "" {
		return RuntimeChoice{Runtime: configuration.Orchestrator.Runtime}
	}
	report := prereq.CheckProviders(ctx, service.prerequisiteProbe(), prereq.OptionsFor(configuration))
	if runtime := report.Runtime(); runtime != "" {
		return RuntimeChoice{Runtime: runtime}
	}
	return RuntimeChoice{Help: report.SignInHelp()}
}
