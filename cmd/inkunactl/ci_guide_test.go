package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/config"
	"gopkg.in/yaml.v3"
)

// ciGuide is docs/ci.md's fenced blocks in one language, in order.
func ciGuide(t *testing.T, language string) []string {
	t.Helper()
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "ci.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(guide), "\r\n", "\n")
	var blocks []string
	for _, block := range regexp.MustCompile("(?ms)^```"+language+"\n(.*?)^```$").FindAllStringSubmatch(text, -1) {
		blocks = append(blocks, block[1])
	}
	return blocks
}

// The guide's sample is run as a job would run it: inkunactl built from this
// checkout, a home with nothing in it, and no credentials.
func TestTheCIGuidesSampleRuns(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the guide's job runs on Linux; Linux and macOS run its script")
	}
	for _, program := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("install %s to run the CI guide's sample", program)
		}
	}
	scripts := ciGuide(t, "bash")
	if len(scripts) != 1 {
		t.Fatalf("docs/ci.md has %d bash blocks, want the sample alone", len(scripts))
	}
	programs, home := t.TempDir(), t.TempDir()
	if output, err := exec.Command("go", "build", "-o", filepath.Join(programs, "inkunactl"), ".").CombinedOutput(); err != nil {
		t.Fatalf("build inkunactl: %v\n%s", err, output)
	}
	command := exec.CommandContext(t.Context(), "bash", "-c", scripts[0])
	command.Dir = home
	command.Env = []string{
		"PATH=" + programs + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("the guide's sample failed: %v\n%s", err, output)
	}
	for _, want := range []string{"a change\n", "true\n"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("the sample did not print %q:\n%s", want, output)
		}
	}
}

// ciWorkflow is what the guide's promises about its workflows depend on.
type ciWorkflow struct {
	On          map[string]any    `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Env         map[string]string `yaml:"env"`
	Jobs        map[string]struct {
		Environment string            `yaml:"environment"`
		Env         map[string]string `yaml:"env"`
		Steps       []struct {
			Name string            `yaml:"name"`
			Run  string            `yaml:"run"`
			Env  map[string]string `yaml:"env"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// The guide's workflows keep what it says of keys: a job with a secret is
// in an environment and no pull request starts it, only a step's env names
// a secret, and no expression is written into a script.
func TestTheCIGuidesWorkflowsProtectTheirSecrets(t *testing.T) {
	t.Parallel()
	protected, configured := 0, 0
	for _, block := range ciGuide(t, "yaml") {
		if !strings.Contains(block, "jobs:") {
			continue
		}
		var workflow ciWorkflow
		if err := yaml.Unmarshal([]byte(block), &workflow); err != nil {
			t.Fatalf("a workflow in docs/ci.md: %v\n%s", err, block)
		}
		if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
			t.Errorf("a workflow's permissions are %v, want to read the contents only", workflow.Permissions)
		}
		inSteps := 0
		for name, job := range workflow.Jobs {
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "${{") {
					t.Errorf("job %s writes an expression into a script:\n%s", name, step.Run)
				}
				for _, value := range step.Env {
					inSteps += strings.Count(value, "secrets.")
				}
				if _, document, found := strings.Cut(step.Run, "<<YAML\n"); found {
					document, _, _ = strings.Cut(document, "\nYAML")
					readsCIConfiguration(t, strings.ReplaceAll(document, "$GITHUB_WORKSPACE", filepath.ToSlash(t.TempDir())))
					configured++
				}
			}
			if inSteps > 0 && job.Environment == "" {
				t.Errorf("job %s has a secret and no environment", name)
			}
		}
		if total := strings.Count(block, "secrets."); total != inSteps {
			t.Errorf("a workflow names %d secrets outside a step's env", total-inSteps)
		}
		if inSteps > 0 {
			protected++
			for _, event := range []string{"pull_request", "pull_request_target"} {
				if _, found := workflow.On[event]; found {
					t.Errorf("%s starts a workflow that has a secret", event)
				}
			}
		}
	}
	if protected != 1 || configured != 1 {
		t.Errorf("docs/ci.md has %d workflows with a secret and %d configurations, want one of each", protected, configured)
	}
}

// readsCIConfiguration checks that Inkuna accepts an inkuna.yaml.
func readsCIConfiguration(t *testing.T, document string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inkuna.yaml")
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	file, _, err := config.ReadFile(path)
	if err == nil {
		err = file.Validate()
	}
	if err != nil {
		t.Errorf("Inkuna refuses the guide's configuration: %v\n%s", err, document)
	}
}
