package grok

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/proc"
)

const (
	minLinuxGlibcMajor = 2
	minLinuxGlibcMinor = 28
	platformProbeLimit = 5 * time.Second
)

// UnsupportedPlatformError reports that Grok Build cannot run on this OS or
// C library.
type UnsupportedPlatformError struct {
	Reason string
}

func (err UnsupportedPlatformError) Error() string { return err.Reason }

// InstallNote is the official Grok Build install command for goos. Grok Build
// installs with a script piped into a shell, so Inkuna shows it and never runs
// it.
func InstallNote(goos string) string {
	if goos == "windows" {
		return "Install Grok Build by running its installer in PowerShell yourself: irm https://x.ai/cli/install.ps1 | iex"
	}
	return "Install Grok Build by running its installer yourself: curl -fsSL https://x.ai/cli/install.sh | bash. It puts grok in ~/.local/bin, which must be on PATH."
}

// CheckPlatform reports whether this machine can run Grok Build. Linux needs
// glibc 2.28 or later; musl (such as Alpine) is not supported.
func CheckPlatform() error {
	return CheckPlatformWith(runtime.GOOS, exec.LookPath, runPlatformProbe, HasMuslLoader)
}

func runPlatformProbe(path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), platformProbeLimit)
	defer cancel()
	return proc.Command(ctx, path, args...).CombinedOutput()
}

// HasMuslLoader reports whether a musl dynamic loader is present under /lib or
// /lib64.
func HasMuslLoader() bool {
	for _, pattern := range []string{"/lib/ld-musl-*.so.1", "/lib64/ld-musl-*.so.1"} {
		if matches, err := filepath.Glob(pattern); err == nil && len(matches) > 0 {
			return true
		}
	}
	return false
}

// CheckPlatformWith checks Grok Build platform support using caller-supplied
// probes, so both prereq and unit tests can evaluate any platform without
// touching the host OS.
func CheckPlatformWith(
	goos string,
	lookPath func(string) (string, error),
	run func(path string, args ...string) ([]byte, error),
	hasMuslLoader func() bool,
) error {
	switch goos {
	case "darwin", "windows":
		return nil
	case "linux":
	default:
		return UnsupportedPlatformError{Reason: fmt.Sprintf("Grok Build is not supported on %s", goos)}
	}
	if lookPath != nil && run != nil {
		// On musl/Alpine, `ldd --version` writes "musl libc (...)" to stderr
		// and exits 1, so output is inspected regardless of exit status.
		if path, err := lookPath("ldd"); err == nil {
			if output, _ := run(path, "--version"); len(output) > 0 {
				if reason, decided := parseLinuxLibc(string(output)); decided {
					if reason != "" {
						return UnsupportedPlatformError{Reason: reason}
					}
					return nil
				}
			}
		}
		if path, err := lookPath("getconf"); err == nil {
			if output, err := run(path, "GNU_LIBC_VERSION"); err == nil && len(output) > 0 {
				if reason, decided := parseLinuxLibc(string(output)); decided {
					if reason != "" {
						return UnsupportedPlatformError{Reason: reason}
					}
					return nil
				}
			}
		}
	}
	if hasMuslLoader != nil && hasMuslLoader() {
		return UnsupportedPlatformError{Reason: muslUnsupportedReason}
	}
	return nil
}

const muslUnsupportedReason = "Grok Build does not support Linux with musl libc (such as Alpine); it requires glibc 2.28 or later"

var libcVersionPattern = regexp.MustCompile(`\b(\d+)\.(\d+)\b`)

func parseLinuxLibc(output string) (reason string, decided bool) {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "musl") {
		return muslUnsupportedReason, true
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	firstLower := strings.ToLower(firstLine)
	if !strings.Contains(firstLower, "glibc") && !strings.Contains(firstLower, "gnu libc") {
		return "", false
	}
	// Prefer the version after the closing parenthesis in banners like
	// "ldd (Ubuntu GLIBC 2.39-0ubuntu8.3) 2.39" or "ldd (GNU libc) 2.27".
	candidate := firstLine
	if index := strings.LastIndexByte(firstLine, ')'); index >= 0 && index+1 < len(firstLine) {
		candidate = firstLine[index+1:]
	}
	match := libcVersionPattern.FindStringSubmatch(candidate)
	if match == nil {
		match = libcVersionPattern.FindStringSubmatch(firstLine)
	}
	if match == nil {
		return "", false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	if major < minLinuxGlibcMajor || (major == minLinuxGlibcMajor && minor < minLinuxGlibcMinor) {
		return fmt.Sprintf("Grok Build requires Linux with glibc %d.%d or later (found glibc %d.%d)", minLinuxGlibcMajor, minLinuxGlibcMinor, major, minor), true
	}
	return "", true
}
