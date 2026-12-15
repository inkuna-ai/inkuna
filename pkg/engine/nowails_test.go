package engine

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// headless are the packages that must run without a window: the engine and
// the CLI that drives one.
var headless = []string{"./pkg/engine", "./cmd/inkunactl"}

// Wails links the desktop's GUI libraries, so the engine must not depend on
// it, directly or through internal/. Each platform's build files differ, so
// each platform is listed.
func TestTheHeadlessPackagesDoNotDependOnWails(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("go", append([]string{"list", "-deps", "-f", "{{.ImportPath}}"}, headless...)...)
			cmd.Dir = "../.."
			cmd.Env = append(os.Environ(), "GOOS="+goos)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("list the headless packages' dependencies: %v\n%s", err, stderr.String())
			}
			for dependency := range strings.FieldsSeq(string(out)) {
				if strings.HasPrefix(dependency, "github.com/wailsapp/") {
					t.Errorf("on %s, %v depend on %s", goos, headless, dependency)
				}
			}
		})
	}
}

// A Linux server has no GUI libraries and often no C compiler, so inkunactl
// must build there without cgo.
func TestInkunactlBuildsForLinuxWithoutCgo(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "build", "-o", filepath.Join(t.TempDir(), "inkunactl"), "./cmd/inkunactl")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build inkunactl for Linux without cgo: %v\n%s", err, out)
	}
}
