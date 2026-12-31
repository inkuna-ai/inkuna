package app

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/a2a/remote"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/routing"
	agentruntime "github.com/inkuna-ai/inkuna/internal/runtime"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/skill"
	"github.com/inkuna-ai/inkuna/internal/storage"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakeruntime"
	"github.com/inkuna-ai/inkuna/internal/worktree"
)

// configured is a workspace of its own with everything the configuration
// hash covers set, and secret written everywhere one can be declared or a
// person could paste one.
type configured struct {
	repository, dataDir string
	file                config.File
	environment         map[string]string
	runtime             domain.Runtime
	secret              string
	policies            []registeredPolicy
}

func newConfigured(t *testing.T, secret string) *configured {
	t.Helper()
	setup := &configured{repository: filepath.Join(t.TempDir(), "workspace"), dataDir: t.TempDir(), environment: map[string]string{}, runtime: domain.RuntimeClaude, secret: secret}
	setup.write(t, ".inkuna/rules.yaml", "version: 2\n# "+secret+"\nrules:\n  - name: fix\n    when: {kind: [bugfix]}\n    then:\n      stages:\n        - {id: tidy, use: tidy}\n        - {use: approval, dependsOn: [tidy]}\n")
	setup.write(t, ".inkuna/agents/fixer.md", "---\nname: fixer\ndescription: Fixes\npermission: worktree-write\nsecrets: [API_TOKEN]\n---\nFix it with "+secret+".\n")
	setup.write(t, ".inkuna/skills/style/SKILL.md", "---\nname: style\ndescription: Style\n---\nWrite well. "+secret+"\n")
	setup.write(t, ".inkuna/skills/style/reference.md", "More. "+secret+"\n")
	setup.write(t, ".inkuna/branching.yaml", strings.Replace(roundsBranching, "\ntracker: github", "\ntracker: linear", 1))
	setup.writeData(t, "stages/shared.yaml", "version: 2\nstages:\n  tidy: {kind: evaluation, commands: [[\"go\", \"vet\", \""+secret+"\"]]}\n")
	setup.writeData(t, "agents/helper.md", "---\nname: helper\ndescription: Helps\npermission: read-only\n---\nHelp.\n")
	file := config.DefaultFile()
	file.Secrets = append(file.Secrets, config.SecretRef{Name: "API_TOKEN"})
	file.Runtimes["custom"] = config.RuntimeConfig{Label: "Custom", Binary: "custom-cli", Args: []string{"--token", secret, "--root", setup.repository}, ReadOnlyArgs: []string{"--read-only"}, Stdin: "prompt", Output: "text", Secrets: []string{"API_TOKEN"}}
	file.MCPServers = []config.MCPServerConfig{{Name: "files", Command: []string{"files", "--key=" + secret, setup.dataDir}, Env: map[string]string{"TOKEN": "API_TOKEN"}}}
	file.RemoteAgents = []config.RemoteAgentConfig{{Name: "advisor", CardURL: "https://example.com/card?key=" + secret, Enabled: true, Secret: "API_TOKEN", Description: "Advises " + secret,
		Pinned: &remote.Pin{Digest: "sha256:card", URL: "https://example.com/a2a", ProtocolVersion: "1.0", FetchedAt: time.Now().Format(time.RFC3339Nano)}}}
	setup.file = file
	return setup
}

func writeUnder(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (setup *configured) write(t *testing.T, name, content string) {
	t.Helper()
	writeUnder(t, setup.repository, name, content)
}

func (setup *configured) writeData(t *testing.T, name, content string) {
	t.Helper()
	writeUnder(t, setup.dataDir, name, content)
}

// digest is what a run would record.
func (setup *configured) digest(t *testing.T) runConfiguration {
	t.Helper()
	current, err := config.FromFileIn(func(name string) string { return setup.environment[name] }, setup.dataDir, filepath.Join(setup.dataDir, "inkuna.yaml"), true, setup.file)
	if err != nil {
		t.Fatal(err)
	}
	store := secrets.NewMemory()
	if err := store.Set("API_TOKEN", setup.secret); err != nil {
		t.Fatal(err)
	}
	service := &Service{extensions: &extensionRegistry{policies: setup.policies}, config: current, dataDir: setup.dataDir, secrets: secrets.Resolver{Store: store, Environ: func(string) string { return "" }}}
	registry, _, err := service.agentRegistry(setup.repository)
	if err != nil {
		t.Fatal(err)
	}
	packages, err := skill.Discover(filepath.Join(setup.repository, ".inkuna", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	project := storage.Project{ID: "project", Repository: setup.repository, DefaultRuntime: setup.runtime}
	if _, _, _, err := service.loadRules(project); err != nil {
		t.Fatal(err)
	}
	taken, err := service.digestConfiguration(project, registry, packages)
	if err != nil {
		t.Fatal(err)
	}
	return taken
}

// differing are the parts two configurations differ in.
func differing(before, after runConfiguration) []string {
	var names []string
	for name := range after.parts {
		if before.parts[name] != after.parts[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// Both the path and the secret's value differ here, and each secret has a
// character JSON escapes, which a search of the encoded text would miss.
func TestTheConfigurationHashHoldsNoPathAndNoSecret(t *testing.T) {
	t.Parallel()
	first := newConfigured(t, `s3cr<t-one`).digest(t)
	second := newConfigured(t, `another&value`).digest(t)
	if first.hash != second.hash || !maps.Equal(first.parts, second.parts) {
		t.Fatalf("the same configuration in two places, with another secret, differs in %v", differing(first, second))
	}
	if first.hash == "" || len(first.parts) != 17 {
		t.Fatalf("configuration = %+v, want a hash over 17 parts", first)
	}
}

func TestEachCoveredSettingChangesTheConfigurationHash(t *testing.T) {
	t.Parallel()
	calls, confidence, premium := 5, 0.9, 0.5
	for name, change := range map[string]struct {
		part string
		make func(*testing.T, *configured)
	}{
		"a rule":        {configurationRules, func(t *testing.T, s *configured) { s.write(t, ".inkuna/rules.yaml", "version: 2\nrules: []\n") }},
		"no rules file": {configurationRules, func(t *testing.T, s *configured) { _ = os.Remove(filepath.Join(s.repository, ".inkuna", "rules.yaml")) }},
		"a shared stage it uses": {configurationRules, func(t *testing.T, s *configured) {
			s.writeData(t, "stages/shared.yaml", "version: 2\nstages:\n  tidy: {kind: evaluation, commands: [[\"go\", \"build\"]]}\n")
		}},
		"a repository agent": {configurationAgents, func(t *testing.T, s *configured) {
			s.write(t, ".inkuna/agents/fixer.md", "---\nname: fixer\ndescription: Fixes\npermission: worktree-write\n---\nFix it.\n")
		}},
		"a global agent": {configurationAgents, func(t *testing.T, s *configured) {
			s.writeData(t, "agents/helper.md", "---\nname: helper\ndescription: Helps\npermission: read-only\n---\nHelp more.\n")
		}},
		"a skill": {configurationSkills, func(t *testing.T, s *configured) {
			s.write(t, ".inkuna/skills/style/SKILL.md", "---\nname: style\ndescription: Style\n---\nWrite.\n")
		}},
		"a file beside a skill": {configurationSkills, func(t *testing.T, s *configured) { s.write(t, ".inkuna/skills/style/reference.md", "Less.\n") }},
		"the tracker":           {configurationTracker, func(t *testing.T, s *configured) { s.write(t, ".inkuna/branching.yaml", roundsBranching) }},
		"a runtime's arguments": {configurationRuntimes, func(_ *testing.T, s *configured) {
			entry := s.file.Runtimes["custom"]
			entry.Args = []string{"--fast"}
			s.file.Runtimes["custom"] = entry
		}},
		"a runtime's program": {configurationRuntimes, func(_ *testing.T, s *configured) { s.environment[config.EnvClaudeBinary] = "claude-next" }},
		"a runtime's user config": {configurationRuntimes, func(_ *testing.T, s *configured) {
			entry := s.file.Runtimes[domain.RuntimeClaude]
			entry.UserConfig = true
			s.file.Runtimes[domain.RuntimeClaude] = entry
		}},
		"an MCP server's tools":   {configurationMCPServers, func(_ *testing.T, s *configured) { s.file.MCPServers[0].Tools = []string{"read"} }},
		"a remote advisor's card": {configurationRemoteAgents, func(_ *testing.T, s *configured) { s.file.RemoteAgents[0].Pinned.Digest = "sha256:other" }},
		"the orchestrator":        {configurationOrchestrator, func(_ *testing.T, s *configured) { s.environment[config.EnvOrchestratorModel] = "other" }},
		"Jev's confidence":        {configurationOrchestrator, func(_ *testing.T, s *configured) { s.file.Orchestrator.Jev.MinConfidence = &confidence }},
		"the workers at once":     {configurationConcurrency, func(_ *testing.T, s *configured) { s.environment[config.EnvMaxConcurrency] = "9" }},
		"a timeout":               {configurationTimeouts, func(_ *testing.T, s *configured) { s.file.Timeouts.Worker = "7m" }},
		"a context budget":        {configurationBudgets, func(_ *testing.T, s *configured) { s.file.Budgets.Objective = 1234 }},
		"what a check keeps":      {configurationChecks, func(_ *testing.T, s *configured) { s.file.Checks.LogBytes = 8192 }},
		"a run limit":             {configurationLimits, func(_ *testing.T, s *configured) { s.file.Limits.Run.Calls = &calls }},
		"a price":                 {configurationPricing, func(_ *testing.T, s *configured) { s.file.Pricing.PremiumRequest = &premium }},
		"a policy":                {configurationPolicies, func(_ *testing.T, s *configured) { s.policies = []registeredPolicy{{name: "guard"}} }},
		"the default runtime":     {configurationDefaultRuntime, func(_ *testing.T, s *configured) { s.runtime = domain.RuntimeCodex }},
		"the routing": {configurationRouting, func(_ *testing.T, s *configured) {
			s.file.Routing.Bands = map[domain.Runtime][]routing.Band{domain.RuntimeClaude: {{Minimum: 1, Maximum: 10, Model: "one"}}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setup := newConfigured(t, "s3cret-value")
			before := setup.digest(t)
			change.make(t, setup)
			after := setup.digest(t)
			if parts := differing(before, after); !slices.Equal(parts, []string{change.part}) || before.hash == after.hash {
				t.Fatalf("it changed %v, want only %s", parts, change.part)
			}
		})
	}
}

// What differs between two machines, or only in how the app looks, is no
// difference in what a run does.
func TestWhatDoesNotChangeARunDoesNotChangeTheConfigurationHash(t *testing.T) {
	t.Parallel()
	setup := newConfigured(t, "s3cret-value")
	before := setup.digest(t)
	custom := setup.file.Runtimes["custom"]
	custom.Label, custom.Binary = "Renamed", filepath.Join(t.TempDir(), "custom-cli")
	setup.file.Runtimes["custom"] = custom
	setup.file.Notifications.Desktop = !setup.file.Notifications.Desktop
	setup.file.RemoteAgents[0].Pinned.FetchedAt = "2020-01-01T00:00:00Z"
	setup.write(t, ".inkuna/skills/style/.DS_Store", "finder")
	setup.write(t, ".inkuna/skills/style/__pycache__/check.pyc", "cache")
	setup.write(t, ".inkuna/agents/fixer.md", "---\nname: fixer\ndescription: Fixes\npermission: worktree-write\nsecrets: [API_TOKEN]\ncolor: blue\n---\nFix it with s3cret-value.\n")
	setup.writeData(t, "stages/unused.yaml", "version: 2\nstages:\n  unused: {kind: approval}\n")
	if after := setup.digest(t); after.hash != before.hash {
		t.Fatalf("it changed %v", differing(before, after))
	}
}

// slowVersion answers when asked its version only once ready is closed.
type slowVersion struct {
	*fakeruntime.Runtime
	ready chan struct{}
}

func (slow slowVersion) Probe(ctx context.Context) (agentruntime.Capabilities, error) {
	select {
	case <-slow.ready:
		return slow.Runtime.Probe(ctx)
	case <-ctx.Done():
		return agentruntime.Capabilities{}, ctx.Err()
	}
}

func TestARuntimeThatDoesNotSayItsVersionHasNone(t *testing.T) {
	t.Parallel()
	started := time.Now()
	versions := runtimeVersions(context.Background(), []domain.Runtime{"answers", "empty", "slow", "undeclared"}, map[domain.Runtime]agentruntime.AgentRuntime{
		"answers": &fakeruntime.Runtime{Version: "\n 2.1.0 (Fake) \nmore"}, "empty": &fakeruntime.Runtime{}, "slow": slowVersion{Runtime: &fakeruntime.Runtime{Version: "1.0"}},
	}, 50*time.Millisecond)
	if len(versions) != 4 || versions[0].Version == nil || *versions[0].Version != "2.1.0 (Fake)" {
		t.Fatalf("versions = %+v", versions)
	}
	for _, version := range versions[1:] {
		if version.Version != nil {
			t.Errorf("%s has version %q, want none", version.Name, *version.Version)
		}
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("it waited %s for a runtime that never answers", took)
	}
}

// A run records what it ran under each time it goes on, and what it made.
func TestARunRecordsItsConfigurationAndItsPatch(t *testing.T) {
	t.Parallel()
	runtime := writingRuntime()
	runtime.Version = "9.9.9"
	write := runtime.Handle
	failed := false
	runtime.Handle = func(ctx context.Context, request agentruntime.RunRequest) (agentruntime.RunResult, error) {
		result, err := write(ctx, request)
		if strings.HasSuffix(request.RunID, "-fix") && !failed {
			failed = true
			return result, errors.New("the worker crashed after it wrote")
		}
		return result, err
	}
	service := workflowTestService(t, branchingRepository(t, roundsBranching), runtime)
	ctx := context.Background()
	_, run, err := planAndStart(t, service, WorkflowRequestView{Objective: "Fix the login crash #42", Kind: domain.TaskBugfix})
	if err != nil {
		t.Fatal(err)
	}
	settledRun(t, service, run.ID, "failed")
	if left, err := service.store.Uncommitted(ctx, run.ID); err != nil || left == nil || !*left {
		t.Fatalf("a run that failed before its commit left uncommitted = %v, %v; want true", left, err)
	}
	if _, err := service.ResumeWorkflowRun(run.ID, ResumeRequest{Round: 1}); err != nil {
		t.Fatal(err)
	}
	done := settledRun(t, service, run.ID, "completed")
	if left, err := service.store.Uncommitted(ctx, run.ID); err != nil || left == nil || *left {
		t.Fatalf("a completed run left uncommitted = %v, %v; want false", left, err)
	}
	taken, err := service.store.RunConfigurations(ctx, run.ID)
	if err != nil || len(taken) != 2 {
		t.Fatalf("configurations = %+v, %v; want one for each round", taken, err)
	}
	for index, one := range taken {
		if one.Round != index+1 || len(one.Hash) != 64 || one.Hash != taken[0].Hash || len(one.Parts) != 17 || one.InkunaVersion == "" {
			t.Errorf("configuration %d = %+v", index, one)
		}
		if len(one.Runtimes) == 0 || one.Runtimes[0].Version == nil || *one.Runtimes[0].Version != "9.9.9" {
			t.Errorf("runtimes of configuration %d = %+v", index, one.Runtimes)
		}
	}
	commits, err := service.store.Commits(ctx, run.ID)
	if err != nil || len(commits) == 0 {
		t.Fatalf("commits = %+v, %v", commits, err)
	}
	for _, commit := range commits {
		want, err := worktree.DigestPatch(ctx, done.Worktree, done.BaseCommit, commit.Hash)
		if err != nil || commit.PatchSHA256 != want.SHA256 || commit.Tree != want.Tree || want.Tree == "" {
			t.Errorf("commit %s has patch %q and tree %q, want %+v (%v)", commit.Hash, commit.PatchSHA256, commit.Tree, want, err)
		}
	}
}

// A run does not wait for a version: here its runtime says one only once
// its worker has started. And a run without a workspace says nothing of
// uncommitted changes.
func TestARunDoesNotWaitForAVersion(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	runtime := &fakeruntime.Runtime{Handle: func(context.Context, agentruntime.RunRequest) (agentruntime.RunResult, error) {
		close(started)
		return agentruntime.RunResult{}, nil
	}}
	service := workflowTestService(t, t.TempDir(), slowVersion{Runtime: runtime, ready: started})
	service.config.HealthTimeout = 2 * settleTimeout
	run := startSpec(t, service, workflowTestSpec(t, service))
	select {
	case <-started:
	case <-time.After(settleTimeout):
		t.Fatal("the run waited for its runtime's version")
	}
	waitForWorkflowRun(t, service, run.ID, "completed")
	if left, err := service.store.Uncommitted(context.Background(), run.ID); err != nil || left != nil {
		t.Fatalf("uncommitted = %v, %v; want nothing known", left, err)
	}
}

// A run paused at a review has already said what it left. An approval with
// stages after it takes a configuration in the same round, and one with
// nothing after it runs nothing, so it takes none.
func TestAnApprovedReviewTakesAConfigurationOnlyToRunMore(t *testing.T) {
	t.Parallel()
	for kind, want := range map[domain.TaskKind]int{domain.TaskImplementation: 1, domain.TaskDocumentation: 2} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			service, _, run := pausedRun(t, kind)
			ctx := context.Background()
			check := func(when string) {
				t.Helper()
				if left, err := service.store.Uncommitted(ctx, run.ID); err != nil || left == nil || *left {
					t.Fatalf("%s uncommitted = %v, %v; want false", when, left, err)
				}
			}
			check("paused,")
			if _, err := service.ApproveReview(run.ID, 1); err != nil {
				t.Fatal(err)
			}
			settledRun(t, service, run.ID, "completed")
			check("approved,")
			taken, err := service.store.RunConfigurations(ctx, run.ID)
			if err != nil || len(taken) != want {
				t.Fatalf("configurations = %+v, %v; want %d", taken, err, want)
			}
			for _, one := range taken {
				if one.Round != 1 || one.Hash != taken[0].Hash {
					t.Errorf("configuration = %+v, want round 1 with one hash", one)
				}
			}
		})
	}
}
