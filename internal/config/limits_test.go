package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

func readLimitsFile(t *testing.T, text string) (File, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inkuna.yaml")
	if err := os.WriteFile(path, []byte("version: 1\n"+text), 0o600); err != nil {
		t.Fatal(err)
	}
	file, _, err := ReadFile(path)
	return file, err
}

// A project's run limits replace the global ones key by key, and the
// environment's replace both, for every project (ADR-021).
func TestRunLimitsResolveFromTheFileTheProjectAndTheEnvironment(t *testing.T) {
	t.Parallel()
	file, err := readLimitsFile(t, `limits:
  run:
    activeTime: 4h
    calls: 400
    cost: 20.00
repositories:
  - name: web
    path: /src/web
    limits:
      run:
        cost: 5
  - name: api
    path: /src/api
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		path string
		want domain.RunLimits
	}{
		{"the global limits", nil, "/src/api", domain.RunLimits{ActiveTime: 4 * time.Hour, Calls: 400, CostMicros: 20_000_000}},
		{"a project that is not listed takes the global limits", nil, "/src/other", domain.RunLimits{ActiveTime: 4 * time.Hour, Calls: 400, CostMicros: 20_000_000}},
		{"a project's own key, and the global ones it leaves out", nil, "/src/web", domain.RunLimits{ActiveTime: 4 * time.Hour, Calls: 400, CostMicros: 5_000_000}},
		{"the environment wins over the project", map[string]string{EnvRunCost: "7.5", EnvRunCalls: "10", EnvRunActiveTime: "30m"}, "/src/web",
			domain.RunLimits{ActiveTime: 30 * time.Minute, Calls: 10, CostMicros: 7_500_000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configuration, err := FromFileIn(func(name string) string { return tc.env[name] }, t.TempDir(), "", true, file)
			if err != nil {
				t.Fatal(err)
			}
			if got := configuration.RunLimits(tc.path); got != tc.want {
				t.Fatalf("limits = %+v, want %+v", got, tc.want)
			}
		})
	}
	none, err := FromFileIn(func(string) string { return "" }, t.TempDir(), "", false, DefaultFile())
	if err != nil {
		t.Fatal(err)
	}
	if limits := none.RunLimits("/src/web"); !limits.IsZero() {
		t.Fatalf("with nothing set a run has no limits, got %+v", limits)
	}
}

func TestARunLimitThatCannotHoldIsRefusedNamingItsField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text, field, says string }{
		{"an unknown key", "limits:\n  run:\n    tokens: 1000\n", "", "tokens"},
		{"an unknown limit", "limits:\n  project:\n    cost: 5\n", "", "project"},
		{"a zero time", "limits:\n  run:\n    activeTime: 0s\n", "limits.run.activeTime", "at least 1ms"},
		{"a time under a millisecond, kept as none", "limits:\n  run:\n    activeTime: 500us\n", "limits.run.activeTime", "at least 1ms"},
		{"a time that is not one", "limits:\n  run:\n    activeTime: soon\n", "limits.run.activeTime", "duration"},
		{"zero calls", "limits:\n  run:\n    calls: 0\n", "limits.run.calls", "above zero"},
		{"a cost below zero", "limits:\n  run:\n    cost: -1\n", "limits.run.cost", "US dollars"},
		{"a zero cost", "limits:\n  run:\n    cost: 0.00\n", "limits.run.cost", "above zero"},
		{"a cost past a millionth", "limits:\n  run:\n    cost: 0.0000001\n", "limits.run.cost", "6 decimal places"},
		{"a cost in exponent form", "limits:\n  run:\n    cost: 2e3\n", "limits.run.cost", "US dollars"},
		{"a project's bad limit", "repositories:\n  - name: web\n    path: /src/web\n    limits:\n      run:\n        calls: -3\n", "repositories", `repository "web": limits.run.calls`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, err := readLimitsFile(t, tc.text)
			if tc.field == "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("err = %v, want one naming %q", err, tc.says)
				}
				return
			}
			if err == nil {
				t.Fatalf("read %+v, want it refused", file.Limits)
			}
			var found []FieldError
			if parsed, parseErr := readUnchecked(t, tc.text); parseErr == nil {
				found = parsed.Problems()
			}
			if len(found) != 1 || found[0].Field != tc.field || !strings.Contains(found[0].Message, tc.says) {
				t.Fatalf("problems = %+v, want one at %s saying %q", found, tc.field, tc.says)
			}
		})
	}
}

// readUnchecked decodes a file without validating it, so its problems can be
// listed.
func readUnchecked(t *testing.T, text string) (File, error) {
	t.Helper()
	file := DefaultFile()
	decoder := yaml.NewDecoder(strings.NewReader("version: 1\n" + text))
	decoder.KnownFields(true)
	err := decoder.Decode(&file)
	return file, err
}

func TestARunLimitFromTheEnvironmentThatCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	for variable, value := range map[string]string{EnvRunActiveTime: "-1m", EnvRunCalls: "many", EnvRunCost: "free"} {
		_, err := FromFileIn(func(name string) string {
			if name == variable {
				return value
			}
			return ""
		}, t.TempDir(), "", false, DefaultFile())
		if err == nil || !strings.Contains(err.Error(), variable) {
			t.Errorf("%s=%s: err = %v, want one naming the variable", variable, value, err)
		}
	}
}

func TestRunLimitVariablesAreListedAsOverrides(t *testing.T) {
	t.Parallel()
	want := map[string]string{"limits.run.activeTime": EnvRunActiveTime, "limits.run.calls": EnvRunCalls, "limits.run.cost": EnvRunCost}
	got := map[string]string{}
	for _, entry := range fieldVariables {
		if _, ok := want[entry.field]; ok {
			got[entry.field] = entry.variable
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("overrides = %v, want %v", got, want)
	}
}
