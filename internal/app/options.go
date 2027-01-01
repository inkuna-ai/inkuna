package app

import (
	"maps"

	"github.com/inkuna-ai/inkuna/internal/clock"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/prereq"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
)

// Option changes how New builds the service. The desktop passes its window's
// event emitter (WithEmitter). Tests pass the rest to run a whole workflow
// offline, through the same startup a person's Inkuna goes through
// (internal/testutil/fixture).
type Option func(*options)

type options struct {
	clock         clock.Clock
	runtimes      map[domain.Runtime]agentruntime.AgentRuntime
	configuration *config.Config
	secrets       secrets.Store
	environ       func(string) string
	emitter       func(name string, data any)
	backupFailure func(reason error) bool
	probe         prereq.Probe
}

// WithClock makes c the clock that stamps the service's records and IDs, its
// store's, and its bus's, and that its time-based decisions read.
func WithClock(c clock.Clock) Option {
	return func(options *options) { options.clock = c }
}

// WithRuntimes runs each named runtime with the adapter given rather than
// the one its declaration in inkuna.yaml builds, and keeps doing so after a
// save replaces the configuration. A name inkuna.yaml does not declare is
// declared by being given.
func WithRuntimes(runtimes map[domain.Runtime]agentruntime.AgentRuntime) Option {
	return func(options *options) { options.runtimes = maps.Clone(runtimes) }
}

// WithConfiguration uses configuration rather than loading it, so a test
// reads neither the person's inkuna.yaml nor the environment that would
// choose it. Its DataDir must be the directory given to New. A save builds
// the next one with config.FromFileIn, in the environment WithEnvironment
// gave.
func WithConfiguration(configuration config.Config) Option {
	return func(options *options) { options.configuration = &configuration }
}

// WithProbe checks what is installed and signed in through probe rather than
// on this machine, so a test does not depend on the person's CLIs.
func WithProbe(probe prereq.Probe) Option {
	return func(options *options) { options.probe = probe }
}

// WithSecrets keeps secrets in store rather than the keychain, so a test
// never reads a person's keys.
func WithSecrets(store secrets.Store) Option {
	return func(options *options) { options.secrets = store }
}

// WithEnvironment reads every variable the service would read from the
// process's environment through getenv instead: secrets, which the
// environment overrides, and inkuna.yaml's overrides when a save builds the
// configuration again. A test gives it an empty one, so no key a person
// exported is used, by a call to Jev for one, and no setting of theirs, such
// as a timeout or a runtime, changes the run. A nil getenv reads nothing.
func WithEnvironment(getenv func(string) string) Option {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return func(options *options) { options.environ = getenv }
}

// WithEmitter sends the change events the view listens for through emit.
// Without it they are dropped. emit is called from any goroutine, and may be
// called before Startup, when the window cannot receive them yet.
func WithEmitter(emit func(name string, data any)) Option {
	return func(options *options) { options.emitter = emit }
}

// WithBackupFailure has decide say whether Startup migrates a database it
// could not back up first: it is given why, and true migrates it without a
// copy. Without it, such a database is not migrated and Startup fails
// (storage.WithBackupFailure).
func WithBackupFailure(decide func(reason error) bool) Option {
	return func(options *options) { options.backupFailure = decide }
}

// AddEmitter sends the change events the view listens for through emit as
// well, after the emitter the service already has, if any. The engine adds
// its own this way, so a test's emitter keeps working beside it. It is a
// function, not a method, so Wails never offers it to the view.
func AddEmitter(service *Service, emit func(name string, data any)) {
	service.emitMu.Lock()
	defer service.emitMu.Unlock()
	if previous := service.emitter; previous != nil {
		service.emitter = func(name string, data any) {
			previous(name, data)
			emit(name, data)
		}
		return
	}
	service.emitter = emit
}
