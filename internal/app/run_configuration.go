package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/inkuna-ai/inkuna/internal/agent"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/proc"
	"github.com/inkuna-ai/inkuna/internal/rules"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/skill"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/tracker"
	"github.com/inkuna-ai/inkuna/internal/typesafe"
	"github.com/inkuna-ai/inkuna/internal/version"
	"github.com/inkuna-ai/inkuna/internal/worktree"
)

// The parts of the configuration hash, by the names a run manifest lists
// them under (ADR-022). A name is public: renaming one changes every hash.
const (
	configurationRules          = "rules"
	configurationAgents         = "agents"
	configurationSkills         = "skills"
	configurationTracker        = "tracker"
	configurationRuntimes       = "runtimes"
	configurationMCPServers     = "mcpServers"
	configurationRemoteAgents   = "remoteAgents"
	configurationOrchestrator   = "orchestrator"
	configurationConcurrency    = "concurrency"
	configurationTimeouts       = "timeouts"
	configurationBudgets        = "budgets"
	configurationChecks         = "checks"
	configurationLimits         = "limits"
	configurationDefaultRuntime = "defaultRuntime"
	configurationRouting        = "routing"
	configurationPricing        = "pricing"
	configurationPolicies       = "policies"
)

// runConfiguration is a configuration's hash and the digest of each part it
// is over. The zero value is a configuration that could not be read.
type runConfiguration struct {
	hash  string
	parts map[string]string
}

// runConfigurationFor digests what a run of project is about to run under:
// the repository's rules, agents, skills, and tracker settings, and what
// inkuna.yaml and the environment set. A run goes on without a hash when it
// cannot be read, since a measurement never holds up the work it measures.
// The caller keeps the configuration from changing meanwhile, as it does
// for the limits the run takes.
func (service *Service) runConfigurationFor(project storage.Project, registry agent.Registry, packages []skill.Package) runConfiguration {
	taken, err := service.digestConfiguration(project, registry, packages)
	if err != nil {
		log.Printf("inkuna: a run of project %s is recorded without a configuration hash: %v", project.ID, err)
		return runConfiguration{}
	}
	return taken
}

func (service *Service) digestConfiguration(project storage.Project, registry agent.Registry, packages []skill.Package) (runConfiguration, error) {
	hide := service.configurationHider(project)
	ruleSet, err := service.rulesConfiguration(project, hide)
	if err != nil {
		return runConfiguration{}, err
	}
	skills, err := skillsConfiguration(packages, hide)
	if err != nil {
		return runConfiguration{}, err
	}
	current := service.config
	parts := map[string]any{
		configurationRules:          ruleSet,
		configurationAgents:         agentsConfiguration(registry),
		configurationSkills:         skills,
		configurationTracker:        service.trackerConfiguration(project),
		configurationRuntimes:       runtimesConfiguration(current),
		configurationMCPServers:     mcpConfiguration(current.File),
		configurationRemoteAgents:   remoteConfiguration(current.File),
		configurationOrchestrator:   current.Orchestrator,
		configurationConcurrency:    map[string]int{"maxTasks": current.MaxTasks, "maxWorkers": current.MaxConcurrency},
		configurationTimeouts:       timeoutsConfiguration(current),
		configurationBudgets:        current.File.Budgets.WithDefaults(),
		configurationChecks:         map[string]int{"logBytes": current.CheckLogBytes},
		configurationLimits:         current.RunLimits(project.Repository),
		configurationDefaultRuntime: project.DefaultRuntime,
		configurationRouting:        current.RoutingPolicy,
		configurationPricing:        current.Pricing,
		configurationPolicies:       service.extensions.policyNames(),
	}
	taken := runConfiguration{parts: make(map[string]string, len(parts))}
	names := make([]string, 0, len(parts))
	for name, value := range parts {
		if taken.parts[name], err = hide.digest(value); err != nil {
			return runConfiguration{}, fmt.Errorf("digest the %s configuration: %w", name, err)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var whole strings.Builder
	for _, name := range names {
		fmt.Fprintf(&whole, "%s\t%s\n", name, taken.parts[name])
	}
	sum := sha256.Sum256([]byte(whole.String()))
	taken.hash = hex.EncodeToString(sum[:])
	return taken, nil
}

// configurationHider replaces, in what is hashed, each value that must not
// be: the secrets Inkuna knows, wherever a person wrote one, since a hash of
// a short secret can be guessed; and where the repository and the data
// directory are, so the same configuration in two places has one hash.
type configurationHider struct{ replacements [][2]string }

func (service *Service) configurationHider(project storage.Project) configurationHider {
	var secretValues []string
	for _, name := range append(slices.Clone(service.config.SecretNames()), config.EnvLinearAPIKey, typesafe.EnvAPIKey) {
		// A secret whose store does not answer, as on a machine without a
		// keychain, has no value a run could use either.
		if value, _, err := service.secrets.Resolve(name); err == nil && value != "" {
			secretValues = append(secretValues, value)
		}
	}
	// The longest first, so a secret that contains another is replaced whole.
	sort.Slice(secretValues, func(i, j int) bool { return len(secretValues[i]) > len(secretValues[j]) })
	var hide configurationHider
	for _, value := range secretValues {
		hide.replacements = append(hide.replacements, [2]string{value, "{secret}"})
	}
	places := [][2]string{{project.Repository, "{repository}"}, {service.dataDir, "{dataDir}"}}
	sort.SliceStable(places, func(i, j int) bool { return len(places[i][0]) > len(places[j][0]) })
	for _, place := range places {
		// A root, or an unset or relative path, would match far too much.
		path := filepath.Clean(place[0])
		if !filepath.IsAbs(path) || filepath.Dir(path) == path {
			continue
		}
		hide.replacements = append(hide.replacements, [2]string{path, place[1]})
		if slashed := filepath.ToSlash(path); slashed != path {
			hide.replacements = append(hide.replacements, [2]string{slashed, place[1]})
		}
	}
	return hide
}

func (hide configurationHider) text(value string) string {
	for _, replacement := range hide.replacements {
		value = strings.ReplaceAll(value, replacement[0], replacement[1])
	}
	return value
}

// digest is the SHA-256 of value as JSON, object keys in order, with every
// string in it hidden first. Hiding the encoded text instead would miss a
// value JSON escapes, such as a secret with a quote in it.
func (hide configurationHider) digest(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var plain any
	if err := decoder.Decode(&plain); err != nil {
		return "", err
	}
	if data, err = json.Marshal(hide.within(plain)); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func (hide configurationHider) within(value any) any {
	switch value := value.(type) {
	case string:
		return hide.text(value)
	case []any:
		for index := range value {
			value[index] = hide.within(value[index])
		}
		return value
	case map[string]any:
		hidden := make(map[string]any, len(value))
		for key, entry := range value {
			hidden[hide.text(key)] = hide.within(entry)
		}
		return hidden
	}
	return value
}

// rulesConfiguration is the rules file's text and the shared stages and
// groups its flows use from outside it. The text is taken rather than what
// it parses to, so a file that no longer parses, which a run being
// continued does not need, still has a digest.
func (service *Service) rulesConfiguration(project storage.Project, hide configurationHider) (any, error) {
	type shared struct {
		Flow  string       `json:"flow"`
		Name  string       `json:"name"`
		Stage *rules.Stage `json:"stage,omitempty"`
		Group *rules.Group `json:"group,omitempty"`
	}
	var taken struct {
		Exists bool     `json:"exists"`
		Text   string   `json:"text"`
		Shared []shared `json:"shared"`
	}
	path, _ := service.repositoryPath(project, func(repository config.RepositoryConfig) string { return repository.Rules }, rules.RelativePath)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		// Hidden before it is encoded, which would replace any byte that is
		// not UTF-8 and so could split a secret.
		taken.Exists, taken.Text = true, hide.text(string(data))
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	document, _, _, err := service.loadRules(project)
	if err != nil {
		return taken, nil
	}
	for _, usage := range document.Usages() {
		if usage.Definition.Scope != rules.ScopeRepository {
			taken.Shared = append(taken.Shared, shared{Flow: usage.Flow, Name: usage.Definition.Name, Stage: usage.Definition.Stage, Group: usage.Definition.Group})
		}
	}
	return taken, nil
}

// agentsConfiguration is every agent a plan could use on this machine: the
// built-in, global, and repository ones as they override each other. Remote
// advisors are their own part.
func agentsConfiguration(registry agent.Registry) []agent.Definition {
	definitions := make([]agent.Definition, 0)
	for _, definition := range registry.All() {
		if definition.Remote() {
			continue
		}
		// Where the file is, and the keys in it that only other tools read,
		// change nothing about a run.
		definition.Path, definition.Extra = "", ""
		definitions = append(definitions, definition)
	}
	return definitions
}

// skillsConfiguration is the digest of each file of each of the
// repository's skills, by its path under the skills directory: a worker
// given a skill on demand reads its files, not only SKILL.md. Hidden files
// and Python's caches are left out, as they come and go without anyone
// changing the skill.
func skillsConfiguration(packages []skill.Package, hide configurationHider) (map[string]string, error) {
	files := make(map[string]string)
	for _, current := range packages {
		err := filepath.WalkDir(current.Directory, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path != current.Directory && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "__pycache__") {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(current.Directory, path)
			if err != nil {
				return err
			}
			name := current.ID + "/" + filepath.ToSlash(relative)
			// A link counts as the file it leads to, and one that leads to
			// anything else only as being there.
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				files[name] = ""
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256([]byte(hide.text(string(data))))
			files[name] = hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read skill %s: %w", current.ID, err)
		}
	}
	return files, nil
}

// trackerConfiguration is what a run may write to the tracker. Settings
// that cannot be read allow nothing, whatever is wrong with them.
func (service *Service) trackerConfiguration(project storage.Project) any {
	settings, err := tracker.Resolve(project.Repository, service.config.File.TrackerOverride(project.Repository))
	settings.Path, settings.Note = "", ""
	return struct {
		Settings tracker.Settings `json:"settings"`
		Invalid  bool             `json:"invalid"`
	}{settings, err != nil}
}

// runtimesConfiguration is each runtime the machine declares, without its
// label, which only the app shows, and how its version is asked for. Its
// program counts by its file's name: where that is belongs to the machine,
// and which version it is, to the run's runtime versions.
func runtimesConfiguration(current config.Config) any {
	type entry struct {
		Name         domain.Runtime `json:"name"`
		Preset       domain.Runtime `json:"preset"`
		Program      string         `json:"program"`
		Args         []string       `json:"args"`
		ReadOnlyArgs []string       `json:"readOnlyArgs"`
		WriteArgs    []string       `json:"writeArgs"`
		Stdin        string         `json:"stdin"`
		Output       string         `json:"output"`
		UserConfig   bool           `json:"userConfig"`
		UserMCP      []string       `json:"userMcp"`
		Secrets      []string       `json:"secrets"`
	}
	entries := make([]entry, 0, len(current.Runtimes))
	for _, spec := range current.Runtimes {
		program := ""
		if spec.Binary != "" {
			program = strings.TrimSuffix(filepath.Base(spec.Binary), ".exe")
		}
		entries = append(entries, entry{
			Name: spec.Name, Preset: spec.Preset, Program: program, Args: spec.Args, ReadOnlyArgs: spec.ReadOnlyArgs, WriteArgs: spec.WriteArgs,
			Stdin: spec.Stdin, Output: spec.Output, UserConfig: spec.UserConfig, UserMCP: spec.UserMCP, Secrets: current.RuntimeSecrets[spec.Name],
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries
}

// mcpConfiguration is each declared MCP server. It names the secrets a
// server is given, never their values.
func mcpConfiguration(file config.File) []config.MCPServerConfig {
	servers := slices.Clone(file.MCPServers)
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	return servers
}

// remoteConfiguration is each remote advisor planning may use, without when
// its card was read.
func remoteConfiguration(file config.File) []config.RemoteAgentConfig {
	remotes := make([]config.RemoteAgentConfig, 0)
	for _, entry := range file.RemoteAgents {
		if !entry.Usable() {
			continue
		}
		pinned := *entry.Pinned
		pinned.FetchedAt = ""
		entry.Pinned, entry.MaxArtifactBytes = &pinned, entry.ArtifactBytes()
		remotes = append(remotes, entry)
	}
	sort.Slice(remotes, func(i, j int) bool { return remotes[i].Name < remotes[j].Name })
	return remotes
}

func timeoutsConfiguration(current config.Config) map[string]time.Duration {
	return map[string]time.Duration{
		"planning": current.PlanningTimeout, "worker": current.WorkerTimeout, "verifier": current.VerifierTimeout, "approval": current.ApprovalTimeout,
		"health": current.HealthTimeout, "auth": current.AuthTimeout, "linear": current.LinearTimeout,
	}
}

// defaultVersionTimeout bounds a version command when no health timeout is
// configured.
const defaultVersionTimeout = 3 * time.Second

// longestVersion caps a version kept with a run: it is a fact for a
// manifest, not a place for whatever a CLI prints.
const longestVersion = 200

// recordConfiguration stores the configuration a run is about to run under
// and starts asking its runtimes for their versions, which the run does not
// wait for. The function it returns waits for those answers to be stored,
// each bounded by the health timeout. Nothing here fails a run.
func (service *Service) recordConfiguration(ctx context.Context, runID string, round int, taken runConfiguration, spec domain.WorkflowSpec, deps runDependencies) (wait func()) {
	id, err := service.store.SaveRunConfiguration(context.Background(), storage.RunConfiguration{
		ExecutionID: runID, Round: round, InkunaVersion: version.Current().Version, Hash: taken.hash, Parts: taken.parts,
	})
	if err != nil {
		log.Printf("inkuna: %v", err)
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		versions := runtimeVersions(ctx, planRuntimes(spec), deps.runtimes, deps.versionTimeout)
		if err := service.store.SetRuntimeVersions(context.Background(), id, versions); err != nil {
			log.Printf("inkuna: run %s: %v", runID, err)
		}
	}()
	return func() { <-done }
}

// planRuntimes are the runtimes on this machine a plan's stages use, by
// name.
func planRuntimes(spec domain.WorkflowSpec) []domain.Runtime {
	names := make([]domain.Runtime, 0)
	for _, step := range spec.Steps {
		if step.Kind != domain.StepAgent {
			continue
		}
		name := step.Runtime
		if name == "" {
			name = spec.DefaultRuntime
		}
		if name != domain.RuntimeRemote && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// runtimeVersions asks each runtime for its version, all at once. One that
// does not answer within timeout has none.
func runtimeVersions(ctx context.Context, names []domain.Runtime, runtimes map[domain.Runtime]agentruntime.AgentRuntime, timeout time.Duration) []storage.RuntimeVersion {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	versions := make([]storage.RuntimeVersion, len(names))
	var asked sync.WaitGroup
	for index, name := range names {
		versions[index].Name = name
		runtime, declared := runtimes[name]
		if !declared {
			continue
		}
		asked.Go(func() {
			capabilities, err := runtime.Probe(ctx)
			if err != nil {
				return
			}
			if version := versionLine(capabilities.Version); version != "" {
				versions[index].Version = &version
			}
		})
	}
	asked.Wait()
	return versions
}

// versionLine is the first line of what a version command printed that says
// anything.
func versionLine(output string) string {
	for line := range strings.Lines(output) {
		if line = strings.TrimSpace(line); line != "" {
			return truncateSummary(agentruntime.Redact(line), longestVersion)
		}
	}
	return ""
}

// measuringTimeout bounds what git is asked about a run's result.
const measuringTimeout = time.Minute

// recordUncommitted stores whether a run that is stopping leaves
// uncommitted changes in its workspace. It is called while the run still
// holds the workspace, so another run's changes are never counted as its.
func (service *Service) recordUncommitted(runID string) {
	service.runsMu.RLock()
	path := ""
	if run := service.runs[runID]; run != nil {
		path = run.view.Worktree
	}
	service.runsMu.RUnlock()
	if path == "" {
		return
	}
	// A run Inkuna stops as it quits is measured like any other.
	ctx, cancel := context.WithTimeout(proc.Cleanup(service.context()), measuringTimeout)
	defer cancel()
	var uncommitted *bool
	if changes, err := worktree.PendingChanges(ctx, path); err != nil {
		log.Printf("inkuna: read what run %s left uncommitted: %v", runID, err)
	} else {
		left := len(changes) > 0
		uncommitted = &left
	}
	if err := service.store.SetUncommitted(context.Background(), runID, uncommitted); err != nil {
		log.Printf("inkuna: %v", err)
	}
}

// digestPatch hashes the patch from the run's base commit to the commit
// just made. The commit stands whether or not its patch can be read, so a
// failure is logged and leaves the digest empty.
func (service *Service) digestPatch(ctx context.Context, runID, path, base, commit string) worktree.PatchDigest {
	if base == "" {
		return worktree.PatchDigest{}
	}
	// The commit is made, so its hash is taken even as the run is cancelled.
	ctx, cancel := context.WithTimeout(proc.Cleanup(ctx), measuringTimeout)
	defer cancel()
	digest, err := worktree.DigestPatch(ctx, path, base, commit)
	if err != nil {
		log.Printf("inkuna: hash the patch of run %s: %v", runID, err)
	}
	return digest
}
