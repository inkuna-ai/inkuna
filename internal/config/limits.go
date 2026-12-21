package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// The variables that replace a run limit for every project's runs.
const (
	EnvRunActiveTime = "INKUNA_RUN_ACTIVE_TIME"
	EnvRunCalls      = "INKUNA_RUN_CALLS"
	EnvRunCost       = "INKUNA_RUN_COST"
)

// LimitsConfig bounds what Inkuna does (ADR-021). Run is the only limit so
// far; a later one is added beside it.
type LimitsConfig struct {
	// Run bounds each run as a whole.
	Run RunLimitsConfig `yaml:"run,omitempty" json:"run"`
}

// RunLimitsConfig is a run's limits as written. An empty field sets no
// limit, or, for a repository, keeps the global one.
type RunLimitsConfig struct {
	// ActiveTime is a Go duration above zero, such as 90m or 4h.
	ActiveTime string `yaml:"activeTime,omitempty" json:"activeTime,omitempty"`
	// Calls is a whole number of model calls above zero. It is a pointer so
	// that a written 0 is refused rather than read as no limit.
	Calls *int `yaml:"calls,omitempty" json:"calls,omitempty"`
	// Cost is in US dollars, such as 20 or 2.50. It is kept as written, so
	// the YAML number 20.00 is read from its text, never as a float.
	Cost string `yaml:"cost,omitempty" json:"cost,omitempty"`
}

// over is limits with each field other sets in place of its own.
func (limits RunLimitsConfig) over(other RunLimitsConfig) RunLimitsConfig {
	if strings.TrimSpace(other.ActiveTime) != "" {
		limits.ActiveTime = other.ActiveTime
	}
	if other.Calls != nil {
		limits.Calls = other.Calls
	}
	if strings.TrimSpace(other.Cost) != "" {
		limits.Cost = other.Cost
	}
	return limits
}

// resolve reads the limits as written. Each problem names the key, under
// prefix, and what is wrong with it.
func (limits RunLimitsConfig) resolve(prefix string) (domain.RunLimits, []FieldError) {
	var resolved domain.RunLimits
	var problems []FieldError
	if text := strings.TrimSpace(limits.ActiveTime); text != "" {
		parsed, err := time.ParseDuration(text)
		switch {
		case err != nil:
			problems = append(problems, FieldError{Field: prefix + "activeTime", Message: fmt.Sprintf("%sactiveTime must be a duration such as 90m or 4h: %v", prefix, err)})
		case parsed < time.Millisecond:
			// A run's time is kept in whole milliseconds, where less than
			// one would read as no limit at all.
			problems = append(problems, FieldError{Field: prefix + "activeTime", Message: prefix + "activeTime must be at least 1ms"})
		default:
			resolved.ActiveTime = parsed
		}
	}
	if limits.Calls != nil {
		if *limits.Calls <= 0 {
			problems = append(problems, FieldError{Field: prefix + "calls", Message: prefix + "calls must be a whole number above zero"})
		} else {
			resolved.Calls = *limits.Calls
		}
	}
	if text := strings.TrimSpace(limits.Cost); text != "" {
		micros, err := domain.ParseUSD(text)
		if err != nil {
			problems = append(problems, FieldError{Field: prefix + "cost", Message: fmt.Sprintf("%scost: %v", prefix, err)})
		} else {
			resolved.CostMicros = micros
		}
	}
	return resolved, problems
}

// limitsProblems lists what is wrong with the global limits and each
// repository's.
func (file File) limitsProblems() []FieldError {
	_, problems := file.Limits.Run.resolve("limits.run.")
	for _, repository := range file.Repositories {
		if repository.Limits == nil {
			continue
		}
		_, found := repository.Limits.Run.resolve("limits.run.")
		for _, problem := range found {
			problems = append(problems, FieldError{Field: "repositories", Message: fmt.Sprintf("repository %q: %s", repository.Name, problem.Message)})
		}
	}
	return problems
}

// runLimitsFromEnv reads the variables that replace the run limits. A
// variable that is set but wrong is refused, naming it.
func runLimitsFromEnv(getenv func(string) string) (RunLimitsConfig, error) {
	limits := RunLimitsConfig{ActiveTime: strings.TrimSpace(getenv(EnvRunActiveTime)), Cost: strings.TrimSpace(getenv(EnvRunCost))}
	if text := strings.TrimSpace(getenv(EnvRunCalls)); text != "" {
		calls, err := strconv.Atoi(text)
		if err != nil {
			return RunLimitsConfig{}, fmt.Errorf("%s must be a whole number above zero", EnvRunCalls)
		}
		limits.Calls = &calls
	}
	_, problems := limits.resolve("")
	for _, problem := range problems {
		variable := map[string]string{"activeTime": EnvRunActiveTime, "calls": EnvRunCalls, "cost": EnvRunCost}[problem.Field]
		return RunLimitsConfig{}, fmt.Errorf("%s: %s", variable, problem.Message)
	}
	return limits, nil
}

// RunLimits are the limits on a run of the project whose repository is at
// path: the repository's own in inkuna.yaml, key by key, in place of the
// global ones, and the environment's in place of both.
func (configuration Config) RunLimits(path string) domain.RunLimits {
	limits := configuration.File.Limits.Run
	if repository, ok := configuration.File.Repository(path); ok && repository.Limits != nil {
		limits = limits.over(repository.Limits.Run)
	}
	// FromFileIn refused anything resolve would.
	resolved, _ := limits.over(configuration.runLimitsEnv).resolve("")
	return resolved
}
