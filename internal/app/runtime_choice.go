package app

import (
	"context"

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
	choose := service.runtimeChooser()
	service.configMu.RUnlock()
	return choose(ctx), nil
}

// runtimeChooser is the choice under the configuration in force now. The
// caller holds configMu, so a save cannot land between what is read here,
// and may release it before choosing: asking the CLIs takes seconds and
// reads nothing a save replaces.
func (service *Service) runtimeChooser() func(context.Context) RuntimeChoice {
	if runtime := service.config.Orchestrator.Runtime; runtime != "" {
		return func(context.Context) RuntimeChoice { return RuntimeChoice{Runtime: runtime} }
	}
	probe, options := service.prerequisiteProbe(), prereq.OptionsFor(service.config)
	return func(ctx context.Context) RuntimeChoice {
		report := prereq.CheckProviders(ctx, probe, options)
		if runtime := report.Runtime(); runtime != "" {
			return RuntimeChoice{Runtime: runtime}
		}
		return RuntimeChoice{Help: report.SignInHelp()}
	}
}
