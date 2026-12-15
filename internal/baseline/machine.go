package baseline

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/proc"
)

// Machine is what the measurements ran on. It names no host or user.
type Machine struct {
	OS        string `json:"os"`
	OSVersion string `json:"osVersion,omitempty"`
	Arch      string `json:"arch"`
	// CPU is the processor go test named in the benchmark output.
	CPU         string `json:"cpu"`
	CPUs        int    `json:"cpus"`
	MemoryBytes uint64 `json:"memoryBytes,omitempty"`
}

// Toolchain is the Go and Node.js the measurements ran on, and the versions
// CI pins (docs/building.md).
type Toolchain struct {
	Go         string `json:"go"`
	GoPinned   string `json:"goPinned"`
	Node       string `json:"node,omitempty"`
	NodePinned string `json:"nodePinned"`
}

// commandTimeout bounds each command the baseline runs to describe the
// machine and the checkout.
const commandTimeout = 10 * time.Second

// output runs a program directly, never through a shell, and returns its
// trimmed output.
func output(ctx context.Context, directory string, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	command := proc.Command(ctx, argv[0], argv[1:]...)
	command.Dir = directory
	data, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("run %s: %w", strings.Join(argv, " "), err)
	}
	return string(bytes.TrimSpace(data)), nil
}

func readSource(ctx context.Context, root string) (Source, error) {
	commit, err := output(ctx, root, "git", "rev-parse", "HEAD")
	if err != nil {
		return Source{}, err
	}
	// baseline/ is what this run writes, so its changes do not make the
	// measured tree dirty.
	status, err := output(ctx, root, "git", "status", "--porcelain", "--untracked-files=no", "--", ".", ":(exclude)"+Directory)
	if err != nil {
		return Source{}, err
	}
	base, err := output(ctx, root, "git", "merge-base", "HEAD", "origin/main")
	if err != nil {
		return Source{}, err
	}
	return Source{Commit: commit, Dirty: status != "", Base: base}, nil
}

var toolchainLine = regexp.MustCompile(`(?m)^toolchain (go\S+)`)

// ErrUnpinnedGo is returned when the baseline is collected with a Go other
// than the one go.mod's toolchain line pins: its numbers would not be CI's.
var ErrUnpinnedGo = fmt.Errorf("the baseline must be measured on the Go go.mod pins")

func readToolchain(ctx context.Context, root string) (Toolchain, error) {
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return Toolchain{}, fmt.Errorf("read go.mod: %w", err)
	}
	match := toolchainLine.FindSubmatch(goMod)
	if match == nil {
		return Toolchain{}, fmt.Errorf("go.mod has no toolchain line")
	}
	node, err := os.ReadFile(filepath.Join(root, ".node-version"))
	if err != nil {
		return Toolchain{}, fmt.Errorf("read .node-version: %w", err)
	}
	result := Toolchain{Go: runtime.Version(), GoPinned: string(match[1]), NodePinned: "v" + strings.TrimSpace(string(node))}
	if result.Go != result.GoPinned {
		return Toolchain{}, fmt.Errorf("%w: this is %s, go.mod pins %s (task baseline sets GOTOOLCHAIN)", ErrUnpinnedGo, result.Go, result.GoPinned)
	}
	// The frontend's coverage ran on whatever Node.js is installed, which
	// the baseline records rather than refuses.
	result.Node, _ = output(ctx, root, "node", "--version")
	return result, nil
}

func readMachine(ctx context.Context, cpu string) Machine {
	machine := Machine{OS: runtime.GOOS, Arch: runtime.GOARCH, CPU: cpu, CPUs: runtime.NumCPU()}
	// Each is best effort: a machine the commands do not know still gets a
	// baseline, without these details.
	switch runtime.GOOS {
	case "darwin":
		machine.OSVersion, _ = output(ctx, ".", "sw_vers", "-productVersion")
		if memory, err := output(ctx, ".", "sysctl", "-n", "hw.memsize"); err == nil {
			machine.MemoryBytes, _ = strconv.ParseUint(memory, 10, 64)
		}
	case "linux":
		if release, err := os.ReadFile("/etc/os-release"); err == nil {
			if match := regexp.MustCompile(`(?m)^PRETTY_NAME="?([^"\n]+)"?`).FindSubmatch(release); match != nil {
				machine.OSVersion = string(match[1])
			}
		}
		if info, err := os.ReadFile("/proc/meminfo"); err == nil {
			if match := regexp.MustCompile(`(?m)^MemTotal:\s+(\d+) kB`).FindSubmatch(info); match != nil {
				kilobytes, _ := strconv.ParseUint(string(match[1]), 10, 64)
				machine.MemoryBytes = kilobytes * 1024
			}
		}
	}
	return machine
}
