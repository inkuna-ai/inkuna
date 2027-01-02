package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inkuna-ai/inkuna/internal/a2a"
	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/antigravity"
	"github.com/inkuna-ai/inkuna/internal/artifact"
	inkunaclaude "github.com/inkuna-ai/inkuna/internal/claude"
	"github.com/inkuna-ai/inkuna/internal/clock"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/filelock"
	inkunagithub "github.com/inkuna-ai/inkuna/internal/github"
	"github.com/inkuna-ai/inkuna/internal/grok"
	"github.com/inkuna-ai/inkuna/internal/linear"
	"github.com/inkuna-ai/inkuna/internal/notify"
	"github.com/inkuna-ai/inkuna/internal/prereq"
	"github.com/inkuna-ai/inkuna/internal/proc"
	"github.com/inkuna-ai/inkuna/internal/routing"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
	"github.com/inkuna-ai/inkuna/internal/version"
	"github.com/inkuna-ai/inkuna/pkg/extension"
)

// Service is the Wails-bound application facade. Every exported method is a
// binding callable from the React view, which is why its lifecycle is the
// functions Startup, Shutdown, and Abandon rather than methods.
type Service struct {
	// lifetime is the context everything the service does runs under, and
	// carries processes, so every process it starts carries its mark.
	// Shutdown ends it, and with it every process still running, such as a
	// sign-in waiting for the person.
	lifetime    context.Context
	endLifetime context.CancelFunc
	// processes counts what the service started that is still running, for
	// Shutdown to wait for.
	processes *proc.Owner
	dataDir   string
	// discovered is set when startup found the data directory itself (default
	// location, locator, or environment) rather than being handed one. Only
	// then may a save touch the files startup reads to find it.
	discovered bool
	// relocatedTo holds the configuration files this process wrote into a
	// newly chosen data directory, which later saves may keep current.
	relocatedTo map[string]bool
	// extensions is what the build's extensions registered, fixed by New.
	extensions *extensionRegistry
	// outbox delivers queued records to the registered sinks; nil in a
	// build without one.
	outbox *outboxDelivery
	// a2aStates is the last state of each unfinished A2A task an audit
	// event was recorded for, so a task's snapshots record its changes of
	// state rather than every message.
	a2aStatesMu sync.Mutex
	a2aStates   map[string]a2a.TaskState
	// answerers are who answered each permission request still being
	// delivered, by input ID, so the policies are asked about the person
	// who allowed it rather than whoever is asked for later.
	answerersMu sync.Mutex
	answerers   map[string]extension.Principal
	// agentFilesMu is held by an agent save from the check that its name
	// is free to the write, and by a deletion, so two saves cannot both find
	// a name free, which the policies' answer would otherwise leave seconds
	// to do, and the second silently replace the first.
	agentFilesMu sync.Mutex
	// auditWG tracks the audit events of saves and deletions still being
	// queued (auditChange).
	auditWG sync.WaitGroup
	// sourcesWG tracks the refresh of the definition sources' snapshots
	// that startup begins, which sourcesCancel stops.
	sourcesWG     sync.WaitGroup
	sourcesCancel context.CancelFunc
	config        config.Config
	// configMu orders a configuration save against starting a run: a save
	// holds it to replace config, and a start holds it from checking
	// the approval until the run has copied its dependencies, so a run
	// starts with the configuration it was approved against.
	configMu sync.RWMutex
	// clock stamps every record and ID the service, its store, and its bus
	// make, and is what time-based decisions read; nil is clock.System.
	clock     clock.Clock
	store     *storage.Store
	artifacts *artifact.Store
	// runtimes holds one adapter per declared runtime, keyed by name. A save
	// replaces the map while runs and bindings read it, so runtimesMu guards
	// every access; the map itself is never edited after it is installed.
	runtimesMu sync.RWMutex
	runtimes   map[domain.Runtime]agentruntime.AgentRuntime
	// givenRuntimes are the adapters New was given (WithRuntimes), which
	// stand in for the declared ones of the same name across saves.
	givenRuntimes map[domain.Runtime]agentruntime.AgentRuntime
	// probe stands in for this machine when the prerequisites are checked
	// (WithProbe); nil is this machine.
	probe prereq.Probe
	// built is every adapter a configuration installed, the ones a save
	// replaced included, since a call that started under one may still be
	// running. Shutdown closes them all.
	built       []agentruntime.AgentRuntime
	claudeAuth  inkunaclaude.Runner
	github      inkunagithub.Runner
	http        *http.Client
	secretStore secrets.Store
	// grokPlatformCheck overrides grok.CheckPlatform in tests.
	grokPlatformCheck func() error
	secrets           secrets.Resolver
	// environ is the environment secrets and inkuna.yaml's overrides are
	// read from when New was given one (WithEnvironment); nil is the
	// process's.
	environ func(string) string
	// newTypeSafe builds TypeSafe's client for a key; nil is the real API.
	// Tests point it at a fake server, since the endpoint is not configurable.
	newTypeSafe func(key string) (*typesafe.Client, error)
	// jevMu guards jevTrouble: the last problem TypeSafe had with a key,
	// from the doctor check or a plan, which Settings shows as Jev's status.
	jevMu      sync.Mutex
	jevTrouble *jevTrouble
	notifier   notify.Notifier
	bus        *a2a.Bus
	authMu     sync.RWMutex
	linearKey  string
	linearID   string
	linearGen  uint64
	// linearAccess is what Linear said the key of linearAccessGen may
	// write, kept so Connections asks once per key.
	linearAccess    *WriteAccessView
	linearAccessGen uint64
	// trackerMu guards lastTrackerWrites: the last write this process tried
	// on each tracker, which Connections shows when the credential's own
	// answer says nothing.
	trackerMu         sync.Mutex
	lastTrackerWrites map[string]domain.TrackerWrite
	runsMu            sync.RWMutex
	// timelineMu makes numbering, storing, and showing a run's event one
	// step. Events of a run not in memory are numbered from what is stored,
	// so two at once would take the same number. And an event stored while
	// a round put back in memory loads its timeline and registers its run is
	// then in the timeline loaded or added to the view once the run is
	// there, never in neither, as it was when an approval's tracker writes
	// landed between the two.
	timelineMu sync.Mutex
	// timelineLoaded, when set, runs while launchRound holds timelineMu,
	// between loading the round's timeline and registering the run. Tests
	// use it to store an event in that window.
	timelineLoaded func(executionID string)
	// limitPoll is how often a run with an active time limit reads its
	// active time; zero is once a second. Tests make it shorter.
	limitPoll time.Duration
	// reportMu lets one result comment be written at a time, so the ends of
	// two rounds of a run never both make its one comment.
	reportMu sync.Mutex
	// trackerApplyMu lets one batch of agents' tracker changes be applied
	// at a time, an approval's or a retry's, so they reach a tracker in the
	// order they were asked for.
	trackerApplyMu sync.Mutex
	// persistMu orders a run's saves as their copies of its view were
	// taken, so a save copied before the run ended never lands after the
	// one that stored the end.
	persistMu sync.Mutex
	// workspaceMu serializes sending a run back with removing a worktree.
	// RequestChanges holds it from checking the run's worktree until the run
	// is active again, and a removal holds it while it checks the run is
	// still finished and removes, so a round never starts on a worktree
	// being removed, and two sends for one run never both claim its
	// checkout.
	workspaceMu sync.Mutex
	// artifactMu is held for reading while a blob is stored and indexed, and
	// for writing while a delete checks that no task indexes a blob and
	// removes it, so content stored again in between keeps its blob.
	artifactMu sync.RWMutex
	runsWG     sync.WaitGroup
	runs       map[string]*liveExecution
	// starting are workflows whose approval is between its first check for
	// an active run and registering its run, so two approvals of one
	// workflow cannot both ask the policies. Guarded by runsMu.
	starting map[string]bool
	// claimed holds the approvals a start or a withdrawal is acting on, so
	// a withdrawal never lands while a start from the same approval writes.
	// Guarded by runsMu.
	claimed map[string]bool
	// checkouts maps a project checkout to the run writing in it when
	// worktrees are off; one run at a time may.
	checkouts map[string]string
	// syncAttempts holds, under syncMu, when each project last tried to
	// fetch from origin.
	syncAttempts map[string]time.Time
	// branchMu serializes choosing a run's branch name and creating it, so
	// two runs starting together cannot both take the same free name.
	branchMu sync.Mutex
	// syncMu serializes fetching, fast-forwarding, and deleting branches,
	// so none of them measures refs another is still moving.
	syncMu sync.Mutex
	// pullsMu lets one pull request check run at a time, and guards
	// pullChecks, when each project's pull requests were last read.
	pullsMu     sync.Mutex
	pullChecks  map[string]time.Time
	taskSlots   chan struct{}
	assignMu    sync.RWMutex
	assignments map[string]*workerAssignment
	emitMu      sync.RWMutex
	emitter     func(name string, data any)
	// backupFailure decides whether to migrate a database that could not
	// be backed up first (WithBackupFailure); nil refuses.
	backupFailure func(reason error) bool
	lifecycleMu   sync.Mutex
	started       bool
	closing       atomic.Bool
	cancelling    atomic.Bool
	initErr       error
	// unlockData releases the data directory's lock, which this Inkuna
	// holds from opening the store until it quits.
	unlockData func()
	// liveChecks holds the logs of checks whose commands are running, so
	// the view can read them before they are stored.
	checksMu   sync.Mutex
	liveChecks map[string]*checkLog
}

type HealthCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Detail says what Go found and, when the check is not ready, how to
	// fix it.
	Detail   string `json:"detail"`
	Required bool   `json:"required"`
	// Action is the screen of the app that fixes the check, when one does:
	// HealthConnections or HealthSetup. A fix outside the app, such as an
	// install or a CLI's own sign-in, is in Detail instead.
	Action string `json:"action,omitempty"`
}

// The screens a health check's Action can name.
const (
	HealthConnections = "connections"
	HealthSetup       = "setup"
)

// connectedPrerequisites are the prerequisites whose sign-in the
// Connections screen makes.
var connectedPrerequisites = map[string]bool{"gh": true, "claude": true, "antigravity": true, "grok": true}

type Dashboard struct {
	Projects []ProjectView `json:"projects"`
	// RemovedProjects name the removed projects whose history is kept, for
	// the views that list that history; New request and Projects leave them
	// out.
	RemovedProjects []ProjectView `json:"removedProjects"`
	Health          []HealthCheck `json:"health"`
	Defaults        DefaultsView  `json:"defaults"`
	Setup           SetupView     `json:"setup"`
	PendingInputs   int           `json:"pendingInputs"`
	ActiveRuns      int           `json:"activeRuns"`
}

type SetupView struct {
	ConfigPath   string `json:"configPath"`
	ConfigExists bool   `json:"configExists"`
	DataDir      string `json:"dataDir"`
}

type DefaultsView struct {
	MaxConcurrency  int            `json:"maxConcurrency"`
	MaxTasks        int            `json:"maxTasks"`
	PlanningSeconds int            `json:"planningSeconds"`
	WorkerSeconds   int            `json:"workerSeconds"`
	VerifierSeconds int            `json:"verifierSeconds"`
	ApprovalSeconds int            `json:"approvalSeconds"`
	Orchestrator    domain.Runtime `json:"orchestrator"`
	RoutingPolicy   routing.Policy `json:"routingPolicy"`
}

type ProjectView struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Repository     string         `json:"repository"`
	DefaultRuntime domain.Runtime `json:"defaultRuntime"`
	CreatedAt      string         `json:"createdAt"`
	// RemovedAt is when the project was removed; empty while it is connected.
	RemovedAt string `json:"removedAt,omitempty"`
}

type LinearIssueView struct {
	ID            string          `json:"id"`
	Identifier    string          `json:"identifier"`
	Title         string          `json:"title"`
	Description   string          `json:"description"`
	URL           string          `json:"url"`
	Priority      int             `json:"priority"`
	DueDate       string          `json:"dueDate,omitempty"`
	Team          string          `json:"team"`
	State         string          `json:"state"`
	Project       string          `json:"project,omitempty"`
	Parent        string          `json:"parent,omitempty"`
	Labels        []string        `json:"labels"`
	SuggestedKind domain.TaskKind `json:"suggestedKind"`
}

type ProviderAuthenticationView struct {
	Provider      string `json:"provider"`
	Authenticated bool   `json:"authenticated"`
	Account       string `json:"account,omitempty"`
	Detail        string `json:"detail"`
	// Write says whether the credential can write to the tracker, for
	// GitHub and Linear once authenticated.
	Write *WriteAccessView `json:"write,omitempty"`
}

type AuthenticationView struct {
	GitHub      ProviderAuthenticationView `json:"github"`
	Claude      ProviderAuthenticationView `json:"claude"`
	Antigravity ProviderAuthenticationView `json:"antigravity"`
	Grok        ProviderAuthenticationView `json:"grok"`
	Linear      ProviderAuthenticationView `json:"linear"`
}

// New builds the service for dataDir ("" discovers it) after registering
// extensions in order. The zero product is Inkuna's own; with it, no
// extensions, and no options the service is exactly Inkuna's.
func New(dataDir string, product extension.Product, extensions []extension.Extension, opts ...Option) (*Service, error) {
	var chosen options
	for _, option := range opts {
		option(&chosen)
	}
	// Registering first refuses a broken build before anything on disk is
	// read, whatever the configuration says.
	registry, err := registerExtensions(product, extensions)
	if err != nil {
		return nil, fmt.Errorf("register extensions: %w", err)
	}
	var configuration config.Config
	if chosen.configuration != nil {
		configuration = *chosen.configuration
	} else if configuration, err = config.LoadDataDir(dataDir); err != nil {
		return nil, err
	}
	// An extension's section is wrong the way any other line of inkuna.yaml
	// can be, so it refuses startup the same way.
	if registry.unknownSections, err = configureExtensions(configuration.ConfigPath, extensions, configuration.File.Extensions); err != nil {
		return nil, err
	}
	discovered := dataDir == ""
	if discovered {
		dataDir = configuration.DataDir
	}
	configuration.DataDir = dataDir
	service := &Service{
		dataDir:       dataDir,
		discovered:    discovered,
		http:          &http.Client{Timeout: configuration.LinearTimeout},
		linearKey:     configuration.LinearAPIKey,
		runs:          make(map[string]*liveExecution),
		assignments:   make(map[string]*workerAssignment),
		secretStore:   registry.secretStoreOr(secrets.Keyring{}),
		extensions:    registry,
		clock:         chosen.clock,
		givenRuntimes: chosen.runtimes,
		environ:       chosen.environ,
		probe:         chosen.probe,
		emitter:       chosen.emitter,
		backupFailure: chosen.backupFailure,
	}
	if chosen.secrets != nil {
		service.secretStore = chosen.secrets
	}
	service.processes = proc.NewOwner(service.instance())
	service.lifetime, service.endLifetime = context.WithCancel(proc.WithOwner(context.Background(), service.processes))
	service.applyConfig(configuration)
	return service, nil
}

// applyConfig installs a configuration and rebuilds everything derived from
// it. Runs already in flight keep the runtimes they started with.
func (service *Service) applyConfig(configuration config.Config) {
	service.config = configuration
	runtimes := make(map[domain.Runtime]agentruntime.AgentRuntime, len(configuration.Runtimes))
	for _, spec := range configuration.Runtimes {
		spec.Instance = service.instance()
		// config.FromFile validated every declaration; one that still fails is
		// left out, and naming it reports an undeclared runtime.
		if adapter, err := agentruntime.New(spec); err == nil {
			runtimes[spec.Name] = adapter
		}
	}
	service.runtimesMu.Lock()
	// Shutdown closes what a configuration built; a given adapter is its
	// giver's to close.
	for _, adapter := range runtimes {
		service.built = append(service.built, adapter)
	}
	for name, adapter := range service.givenRuntimes {
		runtimes[name] = adapter
	}
	service.runtimes = runtimes
	service.runtimesMu.Unlock()
	service.claudeAuth = inkunaclaude.CLI{Binary: configuration.Binaries.Claude}
	service.github = inkunagithub.CLI{Binary: configuration.Binaries.GitHub}
	if service.secretStore == nil {
		service.secretStore = secrets.NewMemory()
	}
	service.secrets = service.resolver(service.secretStore)
	// An extension's notifiers get every notification, whether or not the
	// desktop shows them.
	var own notify.Notifier = notify.Noop{}
	if configuration.DesktopNotifications {
		own = notify.Desktop{AppName: "Inkuna"}
	}
	service.notifier = service.extensions.notifierWith(own)
	slots := configuration.MaxTasks
	if slots <= 0 {
		slots = 1
	}
	// Replacing the semaphore while runs hold tokens would let old and new
	// runs exceed the limit together, so a new capacity only takes effect
	// once no run is active. A run paused for review holds none.
	service.runsMu.Lock()
	active := 0
	for _, run := range service.runs {
		if !runIdle(run.view.State) {
			active++
		}
	}
	if service.taskSlots == nil || (active == 0 && cap(service.taskSlots) != slots) {
		service.taskSlots = make(chan struct{}, slots)
	}
	service.runsMu.Unlock()
}

// Startup takes the data directory, opens the store, and starts the sinks,
// the bus, and the definition-source refresh. It returns the error that
// stopped it, which the service also keeps: every binding returns it
// (ready), so the desktop's view shows it. Nothing clears it, so a service
// whose startup failed has to be built again. Calling it again returns what
// the first call did, and calling it after Shutdown returns ErrClosed.
func Startup(service *Service) error {
	service.lifecycleMu.Lock()
	defer service.lifecycleMu.Unlock()
	if service.closing.Load() {
		return ErrClosed
	}
	if service.started {
		return service.initErr
	}
	service.started = true
	service.initErr = service.initialize()
	// Adopting may save inkuna.yaml, which takes configMu. It runs here, not
	// in initialize, because a save can be what opens the store, and it
	// holds configMu while it does.
	if service.initErr == nil {
		service.adoptProjects(service.context())
		service.refreshSources()
	}
	return service.initErr
}

// Shutdown ends every run and every process the service started, waits for
// them, and gives up the store and the data directory. It is safe on a
// service whose Startup failed or never ran.
func Shutdown(service *Service) {
	_ = ShutdownWithPolicy(service, context.Background(), false, nil)
}

// ShutdownWithPolicy stops service from accepting new work, either drains
// active runs until ctx expires (when drain is true) or cancels them at once,
// waits for every child process and background task to finish, flushes state,
// closes the store, and releases the data-directory lock. beforeClose, if
// non-nil, runs after active runs and background workers have stopped and
// before the store closes. Without drain, the processes still running when
// ctx ends are ended at once (EndProcessesNow) rather than given time to
// stop, and everything after them is still waited for.
func ShutdownWithPolicy(service *Service, ctx context.Context, drain bool, beforeClose func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// Mark closing under runsMu so any reserveRun either registers in runsWG
	// before Wait begins or sees closing and refuses before committing state.
	service.runsMu.Lock()
	service.closing.Store(true)
	if !drain {
		service.cancelling.Store(true)
	}
	service.runsMu.Unlock()

	var drainErr error
	if drain {
		done := make(chan struct{})
		go func() {
			service.runsWG.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			drainErr = ctx.Err()
			service.runsMu.Lock()
			service.cancelling.Store(true)
			service.runsMu.Unlock()
			service.cancelAllRuns()
			service.closeRuntimes()
			<-done
		}
		if drainErr == nil {
			service.closeRuntimes()
		}
	} else {
		service.cancelAllRuns()
		// After the runs are cancelled, so one whose worker this ends is
		// stored as cancelled, not as failed.
		stop := context.AfterFunc(ctx, func() { EndProcessesNow(service) })
		defer stop()
		service.closeRuntimes()
		service.runsWG.Wait()
	}
	// After the runs and the changes still being audited, so what they
	// recorded last is queued, and before the store closes under the loops.
	service.auditWG.Wait()
	// After the runs, whose tracker results run under the lifetime too.
	service.endProcesses()
	// Every A2A turn's context is a run's or the lifetime, both ended now.
	// A turn's last update is stored, and audited, after its handler
	// returns: one still writing when the store closed would lose that
	// write, and on Windows keep inkuna.db open. What those updates audited
	// is queued before the store closes too.
	if service.bus != nil && !service.bus.WaitServed(processGrace) {
		log.Printf("inkuna: A2A turns still running %s after shutdown began", processGrace)
	}
	service.auditWG.Wait()
	if service.sourcesCancel != nil {
		service.sourcesCancel()
	}
	service.sourcesWG.Wait()
	// After the runs, so what they notified last is queued.
	service.extensions.closeNotifiers()
	service.stopSinks()
	service.extensions.closeExtensions(ctx)
	if beforeClose != nil {
		beforeClose()
	}
	var closeErr error
	if service.store != nil {
		closeErr = service.store.Close()
	}
	if service.unlockData != nil {
		service.unlockData()
		service.unlockData = nil
	}
	if drainErr != nil {
		return drainErr
	}
	return closeErr
}

// EndProcessesNow ends at once every process a service that is cancelling
// its runs still has running, for a person who will not wait for them to
// stop on their own. One still draining its runs is left to finish them.
func EndProcessesNow(service *Service) {
	if service.cancelling.Load() && service.processes != nil {
		service.processes.Kill()
	}
}

// runReservation holds one slot in Service.runsWG reserved before a run,
// round, or tracker-change batch is committed to the store. Once reserved,
// Shutdown waits for the slot to be released or launched and completed, so
// committed work is never stranded without a goroutine.
type runReservation struct {
	service *Service
	used    bool
}

// reserveRun checks that shutdown has not started and increments runsWG under
// runsMu. Callers defer release() and hand the reservation to launch once the
// work is committed.
func (service *Service) reserveRun() (*runReservation, bool) {
	service.runsMu.Lock()
	defer service.runsMu.Unlock()
	return service.reserveRunLocked()
}

// reserveRunLocked is reserveRun for callers that already hold runsMu.
func (service *Service) reserveRunLocked() (*runReservation, bool) {
	if service.closing.Load() {
		return nil, false
	}
	service.runsWG.Add(1)
	return &runReservation{service: service}, true
}

// release frees an unused reservation. Calling it after launch or more than
// once does nothing.
func (reservation *runReservation) release() {
	if reservation == nil || reservation.used {
		return
	}
	reservation.used = true
	reservation.service.runsWG.Done()
}

// launch starts fn on a goroutine that balances the reserved runsWG slot.
func (reservation *runReservation) launch(fn func()) {
	reservation.used = true
	go func() {
		defer reservation.service.runsWG.Done()
		fn()
	}()
}

// fork reserves an additional runsWG slot for companion work launched by a
// caller that already holds an active reservation (so runsWG is already > 0
// and cannot race Wait even if shutdown started after the parent reserved).
func (reservation *runReservation) fork() *runReservation {
	reservation.service.runsWG.Add(1)
	return &runReservation{service: reservation.service}
}

// Abandon leaves service as a crash would, for tests of what the next
// startup on its data directory recovers. It closes the store and gives up
// the directory before it ends anything, so each live run stays as it was
// last stored, and only then stops the runs' work, which can no longer
// record a thing. The service cannot be used again. It is a function rather
// than a method, so Wails does not bind it.
func Abandon(service *Service) {
	if service.store != nil {
		_ = service.store.Close()
	}
	if service.unlockData != nil {
		service.unlockData()
		service.unlockData = nil
	}
	service.cancelAllRuns()
	service.runsWG.Wait()
	service.auditWG.Wait()
	service.endProcesses()
	if service.sourcesCancel != nil {
		service.sourcesCancel()
	}
	service.sourcesWG.Wait()
	service.extensions.closeNotifiers()
	service.stopSinks()
}

// closeRuntimes ends every CLI Inkuna started. A run's workers end with the
// run, but nothing else ends a call made outside one, such as planning, and
// the app would quit with that model still running and billing.
func (service *Service) closeRuntimes() {
	service.runtimesMu.RLock()
	built := slices.Clone(service.built)
	service.runtimesMu.RUnlock()
	var closing sync.WaitGroup
	for _, adapter := range built {
		if closer, ok := adapter.(agentruntime.Closer); ok {
			closing.Go(closer.Close)
		}
	}
	closing.Wait()
}

func DashboardOf(ctx context.Context, service *Service) (Dashboard, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	if err := service.ready(); err != nil {
		return Dashboard{}, err
	}
	projects, err := service.store.AllProjects(ctx)
	if err != nil {
		return Dashboard{}, err
	}
	views, removed := make([]ProjectView, 0, len(projects)), make([]ProjectView, 0)
	for _, project := range projects {
		if project.Removed() {
			removed = append(removed, projectView(project))
		} else {
			views = append(views, projectView(project))
		}
	}
	pending, err := service.store.Inputs(ctx, storage.InputPending, 0)
	if err != nil {
		return Dashboard{}, err
	}
	service.runsMu.RLock()
	active := 0
	for _, run := range service.runs {
		if !terminalRunState(run.view.State) {
			active++
		}
	}
	service.runsMu.RUnlock()
	return Dashboard{Projects: views, RemovedProjects: removed, Health: Doctor(service), Defaults: DefaultsView{
		MaxConcurrency:  service.config.MaxConcurrency,
		MaxTasks:        service.config.MaxTasks,
		PlanningSeconds: int(service.config.PlanningTimeout / time.Second),
		WorkerSeconds:   int(service.config.WorkerTimeout / time.Second),
		VerifierSeconds: int(service.config.VerifierTimeout / time.Second),
		ApprovalSeconds: int(service.config.ApprovalTimeout / time.Second),
		Orchestrator:    service.config.Orchestrator.Runtime,
		RoutingPolicy:   service.routingPolicy(),
	}, Setup: SetupView{ConfigPath: service.config.ConfigPath, ConfigExists: service.config.ConfigExists, DataDir: service.dataDir},
		PendingInputs: len(pending), ActiveRuns: active}, nil
}

// routingPolicy is the configured policy; a configuration that was not built
// by config.FromFile carries none and gets the built-in one.
func (service *Service) routingPolicy() routing.Policy {
	if service.config.RoutingPolicy.Version == 0 {
		return routing.DefaultPolicy()
	}
	return service.config.RoutingPolicy
}

// Doctor reports Inkuna's build, its configuration, and every dependency.
// The prerequisites come from internal/prereq, the checks `inkunactl
// install` runs, so the app, doctor, and install agree on what is missing
// and how to install it. It is a package function rather than a method on
// Service so Wails does not bind it directly.
func Doctor(service *Service) []HealthCheck {
	result := make([]HealthCheck, 0, 24)
	// Not a dependency, but doctor's output is what a user pastes into a bug
	// report, so it says which build they are running.
	result = append(result, HealthCheck{Name: "Inkuna", Status: "ready", Detail: version.Current().String(), Required: false})
	configStatus, configDetail := "missing", "run the setup wizard to create "+service.config.ConfigPath
	if service.config.ConfigExists {
		configStatus, configDetail = "ready", service.config.ConfigPath
	}
	configuration := HealthCheck{Name: "Configuration", Status: configStatus, Detail: configDetail, Required: false}
	if !service.config.ConfigExists {
		configuration.Action = HealthSetup
	}
	result = append(result, configuration)
	report := prereq.Check(service.context(), service.prerequisiteProbe(), prereq.OptionsFor(service.config))
	checked := make(map[string]bool, len(report.Items))
	for _, item := range report.Items {
		checked[item.ID] = true
		result = append(result, prerequisiteHealth(item))
	}
	// Declared runtimes are optional: a task only needs the ones its steps
	// use. Built-in CLIs already checked as prerequisites above are skipped;
	// custom runtimes are always checked even when they share a prerequisite
	// ID such as "node" or "go".
	for _, spec := range service.config.Runtimes {
		if slices.Contains(config.BuiltInRuntimes(), spec.Name) && checked[string(spec.Name)] {
			continue
		}
		result = append(result, service.runtimeHealth(spec))
	}
	orchestratorStatus := "ready"
	orchestratorDetail := "orchestrator runs on " + string(service.config.Orchestrator.Runtime)
	if service.config.Orchestrator.Disabled {
		orchestratorStatus, orchestratorDetail = "missing", "orchestrator disabled; deterministic staffing is used"
	} else if service.config.Orchestrator.Runtime == "" {
		orchestratorDetail = "automatic: each project is planned on its own default runtime"
		if runtime := report.Runtime(); runtime != "" {
			orchestratorDetail += ", and a new project takes " + string(runtime)
		} else {
			orchestratorStatus, orchestratorDetail = "missing", report.SignInHelp()
		}
		if service.config.Orchestrator.Model != "" {
			orchestratorDetail += "; the model " + service.config.Orchestrator.Model + " is not used until an orchestrator runtime is chosen"
		}
	} else if _, err := service.runtimeFor(service.config.Orchestrator.Runtime); err != nil {
		orchestratorStatus, orchestratorDetail = "error", err.Error()
	} else if _, lookErr := exec.LookPath(service.binaryFor(service.config.Orchestrator.Runtime)); lookErr != nil {
		orchestratorStatus, orchestratorDetail = "error", string(service.config.Orchestrator.Runtime)+" binary is not installed; planning falls back to deterministic staffing"
	}
	result = append(result, HealthCheck{Name: "Orchestrator", Status: orchestratorStatus, Detail: orchestratorDetail, Required: false})
	result = append(result, service.jevHealth())
	linear := HealthCheck{Name: "Linear", Status: "ready", Detail: "Linear credential is available; access is verified when an issue is imported", Required: false}
	if service.linearCredential() == "" {
		linear.Status, linear.Action = "missing", HealthConnections
		linear.Detail = "connect Linear, or store " + config.EnvLinearAPIKey + " in the keychain or environment, to import Linear issues"
	}
	result = append(result, linear)
	for _, status := range service.secrets.Statuses(service.config.SecretNames()) {
		check := HealthCheck{Name: "Secret " + status.Name, Status: "ready", Detail: "available from " + string(status.Source), Required: false}
		if !status.Available {
			check.Status, check.Detail, check.Action = "missing", "not set; add it in Setup", HealthSetup
			if status.Detail != "" {
				check.Status, check.Detail = "error", status.Detail
			}
		}
		result = append(result, check)
	}
	result = append(result, service.extensionHealth()...)
	return append(result, service.sinkHealth()...)
}

// prerequisiteProbe is this machine, with Antigravity and Grok Build asked as
// their workers would run them.
func (service *Service) prerequisiteProbe() prereq.Probe {
	if service.probe != nil {
		return service.probe
	}
	environments := map[string][]string{}
	for _, name := range []domain.Runtime{domain.RuntimeAntigravity, domain.RuntimeGrok} {
		if path, err := exec.LookPath(service.binaryFor(name)); err == nil {
			environments[path] = service.runtimeEnvironment(name)
		}
	}
	if len(environments) == 0 {
		return prereq.System{}
	}
	return prereq.System{Environment: environments}
}

// runtimeEnvironment is what a runtime's worker is given: no variable of the
// user's shell, but the secrets the runtime declares (such as GEMINI_API_KEY
// or XAI_API_KEY). One that is not set is left out.
func (service *Service) runtimeEnvironment(name domain.Runtime) []string {
	environment := agentruntime.BaselineEnvironment()
	declared := service.config.SecretNames()
	for _, secretName := range service.config.RuntimeSecrets[name] {
		if !slices.Contains(declared, secretName) {
			continue
		}
		if value, _, err := service.secrets.Resolve(secretName); err == nil && value != "" {
			environment = append(environment, secretName+"="+value)
		}
	}
	return environment
}

// binaryOverrides say where each prerequisite's program can be pointed
// elsewhere, for a missing one installed outside PATH.
var binaryOverrides = map[string]string{
	"git":         "the " + config.EnvGitBinary + " environment variable",
	"go":          "the " + config.EnvGoBinary + " environment variable",
	"node":        "the " + config.EnvNodeBinary + " environment variable",
	"npm":         "the " + config.EnvNPMBinary + " environment variable",
	"gh":          "github.binary in inkuna.yaml",
	"codex":       "runtimes.codex.binary in inkuna.yaml",
	"claude":      "runtimes.claude.binary in inkuna.yaml",
	"copilot":     "runtimes.copilot.binary in inkuna.yaml",
	"antigravity": "runtimes.antigravity.binary in inkuna.yaml",
	"grok":        "runtimes.grok.binary in inkuna.yaml",
}

// prerequisiteHealth shows one prerequisite as a health row. Signed out
// reads as missing, like a missing credential; too old or unreadable is an
// error.
func prerequisiteHealth(item prereq.Item) HealthCheck {
	check := HealthCheck{Name: item.Name, Status: "error", Detail: item.Detail, Required: item.Required}
	switch item.Status {
	case prereq.Present:
		check.Status = "ready"
		// A bug report pastes this, so it says whether the toolchain differs
		// from the one CI's results came from.
		if item.CI != "" {
			check.Detail += "; CI uses " + item.CI
		}
	case prereq.Missing, prereq.SignedOut:
		check.Status = "missing"
	}
	if remedy := item.Remedy(); remedy != "" {
		check.Detail += "; " + remedy
	}
	if override, ok := binaryOverrides[item.ID]; ok && item.Status == prereq.Missing {
		check.Detail += "; or set its path with " + override
	}
	// Connections signs in to these; another CLI signs in in a terminal,
	// as its detail says.
	if item.Status == prereq.SignedOut && len(item.SignIn) > 0 && connectedPrerequisites[item.ID] {
		check.Action = HealthConnections
	}
	return check
}

// runtimeHealth checks a declared runtime's CLI with its version command.
func (service *Service) runtimeHealth(spec agentruntime.Spec) HealthCheck {
	check := HealthCheck{Name: runtimeLabel(spec), Status: "missing", Required: false}
	binary := service.binaryFor(spec.Name)
	path, err := exec.LookPath(binary)
	if err != nil {
		check.Detail = binary + " was not found in PATH; install it or set its absolute path with runtimes." + string(spec.Name) + ".binary in inkuna.yaml"
		return check
	}
	versionArgs := spec.VersionArgs
	if len(versionArgs) == 0 {
		versionArgs = []string{"--version"}
	}
	ctx, cancel := context.WithTimeout(service.context(), service.config.HealthTimeout)
	defer cancel()
	output, err := proc.Command(ctx, path, versionArgs...).CombinedOutput()
	check.Status, check.Detail = "ready", string(output)
	if err != nil {
		check.Status = "error"
	}
	return check
}

// binaryFor is the executable a declared runtime starts. A preset without its
// own binary runs the built-in CLI of that name.
func (service *Service) binaryFor(name domain.Runtime) string {
	for _, spec := range service.config.Runtimes {
		if spec.Name != name {
			continue
		}
		if spec.Binary != "" {
			return spec.Binary
		}
		if spec.Preset != "" {
			return agentruntime.DefaultBinary(spec.Preset)
		}
	}
	return agentruntime.DefaultBinary(name)
}

var builtInRuntimeLabels = map[domain.Runtime]string{
	domain.RuntimeCodex: "Codex", domain.RuntimeClaude: "Claude Code", domain.RuntimeCopilot: "GitHub Copilot",
	domain.RuntimeAntigravity: "Antigravity", domain.RuntimeGrok: "Grok Build",
}

// runtimeLabel is the name the app shows for a runtime.
func runtimeLabel(spec agentruntime.Spec) string {
	if strings.TrimSpace(spec.Label) != "" {
		return strings.TrimSpace(spec.Label)
	}
	if label, builtIn := builtInRuntimeLabels[spec.Name]; builtIn {
		return label
	}
	return string(spec.Name)
}

func ImportLinearIssueOf(ctx context.Context, service *Service, reference string) (LinearIssueView, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	client, err := service.linearClient(service.linearCredential())
	if err != nil {
		return LinearIssueView{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, service.config.LinearTimeout)
	defer cancel()
	issue, err := client.Issue(ctx, reference)
	if err != nil {
		return LinearIssueView{}, err
	}
	view := LinearIssueView{ID: issue.ID, Identifier: issue.Identifier, Title: issue.Title, Description: issue.Description, URL: issue.URL, Priority: issue.Priority, DueDate: issue.DueDate, Team: issue.Team.Name, State: issue.State.Name, Labels: issue.Labels, SuggestedKind: suggestedKind(issue.Labels)}
	if issue.Project != nil {
		view.Project = issue.Project.Name
	}
	if issue.Parent != nil {
		view.Parent = issue.Parent.Identifier + ": " + issue.Parent.Title
	}
	return view, nil
}

func AuthenticationStatusOf(_ context.Context, service *Service) AuthenticationView {
	return AuthenticationView{
		GitHub:      service.githubAuthenticationStatus(),
		Claude:      service.claudeAuthenticationStatus(),
		Antigravity: service.antigravityAuthenticationStatus(),
		Grok:        service.grokAuthenticationStatus(),
		Linear:      service.linearAuthenticationStatus(),
	}
}

func AuthenticateClaudeOf(ctx context.Context, service *Service) (ProviderAuthenticationView, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, service.config.AuthTimeout)
	defer cancel()
	status, err := inkunaclaude.Authenticate(ctx, service.claudeAuth)
	if err != nil {
		return ProviderAuthenticationView{}, err
	}
	return claudeAuthenticationView(status, nil), nil
}

// AuthenticateAntigravityOf signs in to Antigravity with agy's own sign-in.
func AuthenticateAntigravityOf(ctx context.Context, service *Service) (ProviderAuthenticationView, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, service.config.AuthTimeout)
	defer cancel()
	status, err := antigravity.Authenticate(ctx, service.antigravityRunner())
	if err != nil {
		return ProviderAuthenticationView{}, err
	}
	return antigravityAuthenticationView(status, nil), nil
}

// AuthenticateGrokOf signs in to Grok Build with grok's own sign-in.
func AuthenticateGrokOf(ctx context.Context, service *Service) (ProviderAuthenticationView, error) {
	if err := service.checkGrokPlatform(); err != nil {
		return ProviderAuthenticationView{}, err
	}
	ctx, stop := service.bound(ctx)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, service.config.AuthTimeout)
	defer cancel()
	runner := service.grokRunner()
	status, err := grok.Authenticate(ctx, runner)
	if err != nil {
		return ProviderAuthenticationView{}, err
	}
	version, _ := grok.Version(ctx, runner)
	return grokAuthenticationView(status, version, nil), nil
}

func AuthenticateGitHubOf(ctx context.Context, service *Service) (ProviderAuthenticationView, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, service.config.AuthTimeout)
	defer cancel()
	status, err := inkunagithub.Authenticate(ctx, service.github, service.config.GitHubHost, service.config.GitHubProtocol)
	if err != nil {
		return ProviderAuthenticationView{}, err
	}
	view := githubAuthenticationView(status, nil)
	view.Write = service.githubWriteAccess(status)
	return view, nil
}

func AuthenticateLinearOf(ctx context.Context, service *Service, apiKey string) (ProviderAuthenticationView, error) {
	ctx, stop := service.bound(ctx)
	defer stop()
	key := strings.TrimSpace(apiKey)
	client, err := service.linearClient(key)
	if err != nil {
		return ProviderAuthenticationView{}, err
	}
	service.authMu.Lock()
	service.linearGen++
	generation := service.linearGen
	service.authMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, service.config.LinearTimeout)
	defer cancel()
	viewer, err := client.Viewer(ctx)
	if err != nil {
		return ProviderAuthenticationView{}, fmt.Errorf("authenticate Linear: %w", err)
	}
	account := strings.TrimSpace(viewer.Name)
	if account == "" {
		account = strings.TrimSpace(viewer.Email)
	}
	service.authMu.Lock()
	if service.linearGen != generation {
		service.authMu.Unlock()
		return ProviderAuthenticationView{}, errors.New("linear authentication request was superseded")
	}
	service.linearKey = key
	service.linearID = account
	service.authMu.Unlock()
	return ProviderAuthenticationView{Provider: "linear", Authenticated: true, Account: account, Detail: "Authenticated for this Inkuna session", Write: service.linearWriteAccess(client, generation)}, nil
}

func ForgetLinearAuthenticationOf(_ context.Context, service *Service) ProviderAuthenticationView {
	service.authMu.Lock()
	service.linearGen++
	service.linearKey = ""
	service.linearID = ""
	service.linearAccess = nil
	service.authMu.Unlock()
	return ProviderAuthenticationView{Provider: "linear", Detail: "Not authenticated"}
}

func (service *Service) githubAuthenticationStatus() ProviderAuthenticationView {
	ctx, cancel := context.WithTimeout(service.context(), service.config.HealthTimeout)
	defer cancel()
	status, err := inkunagithub.AuthenticationStatus(ctx, service.github, service.config.GitHubHost)
	view := githubAuthenticationView(status, err)
	if err == nil {
		view.Write = service.githubWriteAccess(status)
	}
	return view
}

func (service *Service) claudeAuthenticationStatus() ProviderAuthenticationView {
	ctx, cancel := context.WithTimeout(service.context(), service.config.HealthTimeout)
	defer cancel()
	status, err := inkunaclaude.AuthenticationStatus(ctx, service.claudeAuth)
	return claudeAuthenticationView(status, err)
}

func (service *Service) antigravityRunner() antigravity.Runner {
	return antigravity.CLI{Binary: service.binaryFor(domain.RuntimeAntigravity), Environment: service.runtimeEnvironment(domain.RuntimeAntigravity)}
}

func (service *Service) antigravityAuthenticationStatus() ProviderAuthenticationView {
	ctx, cancel := context.WithTimeout(service.context(), service.config.HealthTimeout)
	defer cancel()
	status, err := antigravity.AuthenticationStatus(ctx, service.antigravityRunner())
	return antigravityAuthenticationView(status, err)
}

func (service *Service) checkGrokPlatform() error {
	if service.grokPlatformCheck != nil {
		return service.grokPlatformCheck()
	}
	return grok.CheckPlatform()
}

func (service *Service) grokRunner() grok.Runner {
	return grok.CLI{Binary: service.binaryFor(domain.RuntimeGrok), Environment: service.runtimeEnvironment(domain.RuntimeGrok)}
}

func (service *Service) grokAuthenticationStatus() ProviderAuthenticationView {
	if err := service.checkGrokPlatform(); err != nil {
		return ProviderAuthenticationView{Provider: "grok", Detail: err.Error()}
	}
	ctx, cancel := context.WithTimeout(service.context(), service.config.HealthTimeout)
	defer cancel()
	runner := service.grokRunner()
	version, versionErr := grok.Version(ctx, runner)
	if errors.Is(versionErr, grok.ErrNotInstalled) {
		return ProviderAuthenticationView{
			Provider: "grok",
			Detail:   "Grok Build is not installed. " + grok.InstallNote(runtime.GOOS),
		}
	}
	status, err := grok.AuthenticationStatus(ctx, runner)
	return grokAuthenticationView(status, version, err)
}

func grokAuthenticationView(status grok.AuthStatus, version string, err error) ProviderAuthenticationView {
	view := ProviderAuthenticationView{Provider: "grok", Authenticated: status.Authenticated, Account: status.Account}
	label := "grok"
	if version != "" {
		label = "grok " + version
	}
	switch {
	case errors.Is(err, grok.ErrNotInstalled):
		view.Detail = "Grok Build is not installed. " + grok.InstallNote(runtime.GOOS)
	case err != nil:
		view.Detail = "Grok Build authentication is unavailable: " + err.Error()
	case status.APIKey:
		view.Detail = "Using " + grok.APIKeyEnv + " through " + label
	case status.Authenticated:
		view.Detail = "Authenticated through " + label
	case status.SignedOut():
		view.Detail = "Not authenticated through " + label
	default:
		view.Detail = "Grok Build cannot sign in: " + status.Detail
	}
	return view
}

func antigravityAuthenticationView(status antigravity.AuthStatus, err error) ProviderAuthenticationView {
	view := ProviderAuthenticationView{Provider: "antigravity", Authenticated: status.Authenticated, Account: status.Account}
	switch {
	case err != nil:
		view.Detail = "Antigravity authentication is unavailable: " + err.Error()
	case status.APIKey:
		view.Detail = "Using a Gemini API key through agy"
	case status.Authenticated:
		view.Detail = "Authenticated through agy"
	case status.SignedOut():
		view.Detail = "Not authenticated through agy"
	default:
		view.Detail = "Antigravity cannot sign in: " + status.Detail
	}
	return view
}

func claudeAuthenticationView(status inkunaclaude.AuthStatus, err error) ProviderAuthenticationView {
	view := ProviderAuthenticationView{Provider: "claude", Authenticated: status.Authenticated}
	if err != nil {
		view.Detail = "Claude Code authentication is unavailable: " + err.Error()
	} else if status.Authenticated {
		view.Detail = "Authenticated through Claude Code"
		if status.Method != "" {
			view.Detail += " via " + status.Method
		}
	} else {
		view.Detail = "Not authenticated through Claude Code"
	}
	return view
}

func githubAuthenticationView(status inkunagithub.AuthStatus, err error) ProviderAuthenticationView {
	view := ProviderAuthenticationView{Provider: "github", Authenticated: status.Authenticated, Account: status.Account}
	if err != nil {
		view.Detail = "GitHub authentication is unavailable: " + err.Error()
	} else if status.Authenticated {
		view.Detail = "Authenticated through gh for " + status.Host
	} else {
		view.Detail = "Not authenticated through gh"
	}
	return view
}

func (service *Service) linearAuthenticationStatus() ProviderAuthenticationView {
	key, identity, generation := service.linearCredentials()
	if key == "" {
		return ProviderAuthenticationView{Provider: "linear", Detail: "Not authenticated"}
	}
	client, err := service.linearClient(key)
	if err != nil {
		return ProviderAuthenticationView{Provider: "linear", Detail: err.Error()}
	}
	if identity != "" {
		return ProviderAuthenticationView{Provider: "linear", Authenticated: true, Account: identity, Detail: "Authenticated for this Inkuna session", Write: service.linearWriteAccess(client, generation)}
	}
	ctx, cancel := context.WithTimeout(service.context(), service.config.LinearTimeout)
	defer cancel()
	viewer, err := client.Viewer(ctx)
	if err != nil {
		return ProviderAuthenticationView{Provider: "linear", Detail: "Linear authentication failed: " + err.Error()}
	}
	account := strings.TrimSpace(viewer.Name)
	if account == "" {
		account = strings.TrimSpace(viewer.Email)
	}
	service.authMu.Lock()
	if service.linearKey == key && service.linearGen == generation {
		service.linearID = account
	}
	service.authMu.Unlock()
	return ProviderAuthenticationView{Provider: "linear", Authenticated: true, Account: account, Detail: "Authenticated from process environment", Write: service.linearWriteAccess(client, generation)}
}

func (service *Service) linearClient(key string) (*linear.Client, error) {
	return linear.NewWithEndpoint(key, service.config.LinearEndpoint, service.http)
}

// linearCredential prefers a session key, then the environment, then the
// keychain entry declared in inkuna.yaml.
func (service *Service) linearCredential() string {
	key, _, _ := service.linearCredentials()
	if key != "" {
		return key
	}
	if service.secrets.Store == nil && service.secrets.Environ == nil {
		return ""
	}
	value, _, err := service.secrets.Resolve(config.EnvLinearAPIKey)
	if err != nil {
		return ""
	}
	return value
}

func (service *Service) linearCredentials() (string, string, uint64) {
	service.authMu.RLock()
	defer service.authMu.RUnlock()
	return service.linearKey, service.linearID, service.linearGen
}

func (service *Service) initialize() error {
	if service.store != nil {
		if err := service.startSinks(); err != nil {
			return fmt.Errorf("start the sinks: %w", err)
		}
		service.ensureBus()
		return nil
	}
	// Before the store opens: opening it marks every live run interrupted,
	// and another Inkuna on this data directory is still running its own.
	unlock, err := LockDataDir(service.dataDir)
	if err != nil {
		return err
	}
	// Holding the lock, and before a run is marked interrupted and can be
	// resumed beside them: what carries this directory's mark now was left
	// running by an Inkuna that crashed.
	if ended, err := proc.EndLeftOver(service.instance(), leftOverGrace); err != nil {
		log.Printf("inkuna: look for workers a crash left running: %v", err)
	} else if ended > 0 {
		log.Printf("inkuna: ended %d worker(s) a crash left running", ended)
	}
	store, err := storage.Open(filepath.Join(service.dataDir, "inkuna.db"), storage.WithClock(service.clock), storage.WithBackupFailure(service.backupFailure))
	if err != nil {
		unlock()
		return err
	}
	artifacts, err := artifact.New(filepath.Join(service.dataDir, "artifacts"))
	if err != nil {
		_ = store.Close()
		unlock()
		return err
	}
	service.store = store
	service.artifacts = artifacts
	// Before anything is recorded, so it is all queued for the sinks: the
	// interrupted runs' ends below, then the bus and every run.
	if err := service.startSinks(); err != nil {
		_ = store.Close()
		service.store = nil
		unlock()
		return fmt.Errorf("start the sinks: %w", err)
	}
	if err := store.MarkInterruptedExecutions(context.Background()); err != nil {
		service.stopSinks()
		service.outbox = nil
		_ = store.Close()
		service.store = nil
		unlock()
		return fmt.Errorf("reconcile interrupted runs: %w", err)
	}
	// After the sinks, so a call rebuilt here is queued for them.
	service.recoverCalls(context.Background())
	service.unlockData = unlock
	service.ensureBus()
	return nil
}

// leftOverGrace is how long a worker a crash left running has to stop when
// asked, at the next startup, before it is killed.
const leftOverGrace = 2 * time.Second

// DataDirLockFile is the file in the data directory whose lock the Inkuna
// using that directory holds.
const DataDirLockFile = "inkuna.lock"

// ErrDataDirInUse is the startup error while another Inkuna holds the data
// directory's lock.
var ErrDataDirInUse = errors.New("another Inkuna is using this data directory")

// ErrClosed is returned once the service or engine has begun shutting down.
var ErrClosed = errors.New("the engine is closed")

// InstanceID names the Inkuna using service's data directory, for the
// desktop's single-instance lock: a second launch on the same directory
// brings the first one's window forward instead, while Inkunas on different
// directories run side by side. It is a function rather than a method, so
// Wails does not bind it.
func InstanceID(service *Service) string {
	dir := service.dataDir
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return "inkuna-" + hex.EncodeToString(sum[:8])
}

// instance is the ID every worker and check this Inkuna starts carries in
// its environment (proc.Mark). A service without a data directory, as some
// tests build, marks nothing: it holds no lock, so the mark would prove
// nothing about who started a process.
func (service *Service) instance() string {
	if service.dataDir == "" {
		return ""
	}
	return InstanceID(service)
}

// LockDataDir takes the data directory's lock, so only one Inkuna at a time
// opens its store. The second would mark the first one's live runs
// interrupted and cancel the questions waiting in its inbox, with the first
// one's workers still running. Any process that writes the store, such as
// inkunactl deleting history, takes it too. While another holds it, the
// error is ErrDataDirInUse and names the directory.
func LockDataDir(dataDir string) (func(), error) {
	unlock, err := filelock.Lock(filepath.Join(dataDir, DataDirLockFile))
	if errors.Is(err, filelock.ErrLocked) {
		return nil, fmt.Errorf("%w (%s): quit it first, or point this one at another directory with %s", ErrDataDirInUse, dataDir, config.EnvDataDir)
	}
	if err != nil {
		return nil, fmt.Errorf("lock the data directory: %w", err)
	}
	return unlock, nil
}

// ensureBus creates the A2A bus on first use and registers the human agent.
func (service *Service) ensureBus() {
	service.runsMu.Lock()
	defer service.runsMu.Unlock()
	if service.bus != nil {
		return
	}
	options := []a2a.Option{a2a.WithErrorHandler(func(err error) { log.Printf("inkuna a2a: %v", err) }), a2a.WithObserver(service.notifyThread), a2a.WithObserver(service.auditTask)}
	// Without a clock of its own the bus keeps its random IDs.
	if service.clock != nil {
		options = append(options, a2a.WithClock(service.clock))
	}
	if service.store != nil {
		options = append(options, a2a.WithPersister(service.store))
	}
	service.bus = a2a.NewBus(options...)
	_ = service.bus.RegisterAgent(agent.HumanCard(), service.serveHumanTask)
	if service.assignments == nil {
		service.assignments = make(map[string]*workerAssignment)
	}
	if service.taskSlots == nil {
		service.taskSlots = make(chan struct{}, 1)
	}
	if service.notifier == nil {
		service.notifier = notify.Noop{}
	}
	if service.secrets.Environ == nil {
		if service.secretStore == nil {
			service.secretStore = secrets.NewMemory()
		}
		service.secrets = service.resolver(service.secretStore)
	}
}

func (service *Service) ready() error {
	if service.closing.Load() {
		return ErrClosed
	}
	if service.initErr != nil {
		return service.initErr
	}
	if service.store == nil {
		service.initErr = service.initialize()
	}
	return service.initErr
}

// context is the service's lifetime (lifetime), or the background for a
// service that New did not build, as some tests build.
// bound is ctx, a caller's, ended also once the service shuts down, and a
// stop that frees it, so work a caller asks for ends when either does. It
// carries the service's process owner, as its lifetime does, so a process
// started under it is marked as this Inkuna's and counted: a crash's
// leftovers are found on the next start, and shutdown waits for it.
func (service *Service) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if service.processes != nil {
		ctx = proc.WithOwner(ctx, service.processes)
	}
	merged, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(service.context(), cancel)
	return merged, func() {
		unhook()
		cancel()
	}
}

func (service *Service) context() context.Context {
	if service.lifetime != nil {
		return service.lifetime
	}
	return context.Background()
}

// processGrace bounds how long Shutdown waits for processes once their
// context has ended. Terminate asks them to stop and exec kills what is
// left after proc.WaitDelay, so this only guards against one never waited on.
const processGrace = 2 * proc.WaitDelay

// endProcesses ends the service's lifetime, which ends every process still
// running under it, and waits for them. A run's are ended already, as is a
// runtime's; what is left was started outside a run, such as a sign-in, a
// version probe, or a git command the view asked for.
func (service *Service) endProcesses() {
	if service.endLifetime == nil {
		return
	}
	service.endLifetime()
	if running := service.processes.Close(processGrace); running > 0 {
		log.Printf("inkuna: %d process(es) still running at shutdown", running)
	}
}

// emit pushes a change notification to the desktop view through the emitter
// it gave (WithEmitter); without one, as in inkunactl, it is dropped.
func (service *Service) emit(name string, data any) {
	service.emitMu.RLock()
	emitter := service.emitter
	service.emitMu.RUnlock()
	if emitter != nil {
		emitter(name, data)
	}
}

// newID is prefix and the time from the service's clock, which never
// repeats, so IDs made in a row stay unique and in order.
func (service *Service) newID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, service.now().UnixNano())
}

// resolver looks secrets up in store and the service's environment.
func (service *Service) resolver(store secrets.Store) secrets.Resolver {
	resolver := secrets.NewResolver(store)
	resolver.Environ = service.getenv()
	return resolver
}

// getenv reads the service's environment: the one New was given, or the
// process's.
func (service *Service) getenv() func(string) string {
	if service.environ != nil {
		return service.environ
	}
	return os.Getenv
}

// now is the time from the service's clock.
func (service *Service) now() time.Time { return clock.Or(service.clock).Now() }

func projectView(project storage.Project) ProjectView {
	view := ProjectView{ID: project.ID, Name: project.Name, Repository: project.Repository, DefaultRuntime: project.DefaultRuntime, CreatedAt: project.CreatedAt.Format(time.RFC3339Nano)}
	if project.Removed() {
		view.RemovedAt = project.RemovedAt.Format(time.RFC3339Nano)
	}
	return view
}

func suggestedKind(labels []string) domain.TaskKind {
	for _, label := range labels {
		switch strings.ToLower(label) {
		case "bug", "defect":
			return domain.TaskBugfix
		case "documentation", "docs":
			return domain.TaskDocumentation
		case "research", "spike":
			return domain.TaskResearch
		}
	}
	return domain.TaskImplementation
}
