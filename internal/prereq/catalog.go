package prereq

import (
	"context"
	"runtime"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/antigravity"
	"github.com/inkuna-ai/inkuna/internal/config"
	"github.com/inkuna-ai/inkuna/internal/grok"
)

// Minimum versions. GoMinimum follows the go directive in go.mod, which a
// test holds it to.
const (
	GoMinimum   = "1.26"
	NodeMinimum = "22"
	// TaskMinimum is the Taskfile schema version Inkuna's Taskfile uses.
	TaskMinimum = "3"
)

// The exact versions CI builds and tests with (docs/building.md). A local
// build needs only the minimums; these say what CI's results came from, so a
// report can show both. toolchain_test.go holds them to go.mod's toolchain
// line, .node-version, and the workflows' setup-task.
const (
	GoCI   = "1.26.12"
	NodeCI = "22.24.0"
	TaskCI = "3.52.0"
)

// platform is a GOOS plus, on Linux, the system package manager found on
// PATH, which decides the install commands shown.
type platform struct {
	os string
	// packages is apt-get, dnf, pacman, or empty on Linux.
	packages string
	// armHomebrew is set on a Mac when the check runs under Rosetta 2 and
	// the Homebrew on PATH is the Apple silicon one. That Homebrew refuses
	// to install from an Intel process ("Cannot install under Rosetta 2 in
	// ARM default prefix"), so its commands run with arch -arm64. The Intel
	// Homebrew in /usr/local runs under Rosetta and is left as it is.
	armHomebrew bool
	// grokUnsupported holds why Grok Build cannot run on this platform, when
	// it cannot (such as Linux with musl or glibc older than 2.28).
	grokUnsupported string
}

// armHomebrewPrefix is where the Apple silicon Homebrew lives.
const armHomebrewPrefix = "/opt/homebrew/"

// linuxPackageManagers are tried in order. A machine with none gets notes
// that name the packages instead of commands.
var linuxPackageManagers = []string{"apt-get", "dnf", "pacman"}

func detectPlatform(ctx context.Context, probe Probe, goos string, translated bool) platform {
	detected := platform{os: goos}
	if goos == "darwin" && translated {
		brew, err := probe.LookPath("brew")
		detected.armHomebrew = err == nil && strings.HasPrefix(brew, armHomebrewPrefix)
	}
	var hasMusl func() bool
	if goos == runtime.GOOS {
		if _, isSystem := underlyingProbe(probe).(System); isSystem {
			hasMusl = grok.HasMuslLoader
		}
	}
	if err := grok.CheckPlatformWith(
		goos,
		probe.LookPath,
		func(path string, args ...string) ([]byte, error) { return probe.Output(ctx, path, args...) },
		hasMusl,
	); err != nil {
		detected.grokUnsupported = err.Error()
	}
	if goos != "linux" {
		return detected
	}
	for _, manager := range linuxPackageManagers {
		if _, err := probe.LookPath(manager); err == nil {
			detected.packages = manager
			break
		}
	}
	return detected
}

func underlyingProbe(probe Probe) Probe {
	if limited, ok := probe.(limitedProbe); ok {
		return limited.Probe
	}
	return probe
}

// OSName is how a GOOS value is shown to people.
func OSName(goos string) string {
	switch goos {
	case "darwin":
		return "macOS"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	}
	return goos
}

// catalog lists the requirements of a platform in the order they are shown.
func catalog(on platform, binaries config.Binaries, versionArgs map[string][]string, goMinimum string) []requirement {
	providerVersion := func(id string) []string {
		if args := versionArgs[id]; len(args) > 0 {
			return args
		}
		if id == "grok" {
			return []string{"version"}
		}
		return []string{"--version"}
	}
	// CI's Go is this build's. A newer source asks for a newer Go, which CI
	// pins in that source, so the check names no CI version for it.
	goCI := GoCI
	if goMinimum != GoMinimum {
		goCI = ""
	}
	requirements := []requirement{
		{id: "git", name: "Git", group: GroupBuild, required: true,
			detect: tool(binaries.Git, "--version"), install: gitInstall(on)},
		{id: "go", name: "Go", group: GroupBuild, required: true, minimum: goMinimum, ci: goCI,
			detect: tool(binaries.Go, "version"), install: goInstall(on, goMinimum)},
		{id: "node", name: "Node.js", group: GroupBuild, required: true, minimum: NodeMinimum, ci: NodeCI,
			detect: tool(binaries.Node, "--version"), install: nodeInstall(on)},
		// npm ships with Node.js, so it installs the same way.
		{id: "npm", name: "npm", group: GroupBuild, required: true,
			detect: tool(binaries.NPM, "--version"), install: nodeInstall(on)},
		{id: "task", name: "Task", group: GroupBuild, required: true, minimum: TaskMinimum, ci: TaskCI,
			detect: tool("task", "--version"), install: taskInstall(on, binaries)},
	}
	requirements = append(requirements, desktop(on)...)
	requirements = append(requirements,
		requirement{id: "gh", name: "GitHub CLI", group: GroupGitHub, required: true,
			detect: tool(binaries.GitHub, "--version"), install: githubInstall(on),
			signedIn: exitStatus(binaries.GitHub, "auth", "status"), signIn: []string{binaries.GitHub, "auth", "login"}},
		requirement{id: "codex", name: "Codex CLI", group: GroupProvider,
			detect: tool(binaries.Codex, providerVersion("codex")...), install: npmInstall(binaries, "@openai/codex"),
			signedIn: exitStatus(binaries.Codex, "login", "status"), signIn: []string{binaries.Codex, "login"}},
		requirement{id: "claude", name: "Claude Code", group: GroupProvider,
			detect: tool(binaries.Claude, providerVersion("claude")...), install: npmInstall(binaries, "@anthropic-ai/claude-code"),
			signedIn: claudeSignedIn(binaries.Claude), signIn: []string{binaries.Claude, "auth", "login"}},
		// Copilot CLI has no status command; it finds its token in the
		// system credential store or the environment when it starts.
		requirement{id: "copilot", name: "GitHub Copilot CLI", group: GroupProvider,
			detect: tool(binaries.Copilot, providerVersion("copilot")...), install: npmInstall(binaries, "@github/copilot"),
			signInUnchecked: true, signIn: []string{binaries.Copilot, "login"}},
		requirement{id: "antigravity", name: "Antigravity CLI", group: GroupProvider,
			detect: tool(binaries.Antigravity, providerVersion("antigravity")...), install: antigravityInstall(on),
			signedIn: antigravitySignedIn(binaries.Antigravity), signIn: []string{binaries.Antigravity, "login"},
			signInFixes: antigravity.SignInFixes},
		grokRequirement(on, binaries, providerVersion),
	)
	return requirements
}

func grokRequirement(on platform, binaries config.Binaries, providerVersion func(string) []string) requirement {
	item := requirement{id: "grok", name: "Grok Build", group: GroupProvider}
	if on.grokUnsupported != "" {
		reason := on.grokUnsupported
		item.detect = func(context.Context, Probe) detection {
			return detection{found: true, broken: true, detail: reason}
		}
		return item
	}
	item.detect = tool(binaries.Grok, providerVersion("grok")...)
	item.install = grokInstall(on)
	item.signedIn = grokSignedIn(binaries.Grok)
	item.signIn = []string{binaries.Grok, "login"}
	item.signInFixes = grok.SignInFixes
	return item
}

// desktop is what the Wails desktop build needs on each platform.
func desktop(on platform) []requirement {
	switch on.os {
	case "darwin":
		return []requirement{{id: "xcode", name: "Xcode Command Line Tools", group: GroupDesktop, required: true,
			detect:  exitsZero("xcode-select", "the Xcode Command Line Tools are not installed", "-p"),
			install: []Step{user("xcode-select", "xcode-select", "--install")}}}
	case "linux":
		return []requirement{
			{id: "cc", name: "C compiler", group: GroupDesktop, required: true,
				detect: tool("cc", "--version"),
				install: linuxPackages(on, "a C compiler",
					[]string{"build-essential"}, []string{"gcc"}, []string{"base-devel"})},
			{id: "gtk", name: "GTK 3", group: GroupDesktop, required: true,
				detect: pkgConfig("gtk+-3.0"),
				install: linuxPackages(on, "the GTK 3 development files and pkg-config",
					[]string{"pkg-config", "libgtk-3-dev"}, []string{"pkgconf-pkg-config", "gtk3-devel"}, []string{"pkgconf", "gtk3"})},
			{id: "webkitgtk", name: "WebKitGTK 4.1", group: GroupDesktop, required: true,
				detect: pkgConfig("webkit2gtk-4.1"),
				install: linuxPackages(on, "the WebKitGTK 4.1 development files",
					[]string{"libwebkit2gtk-4.1-dev"}, []string{"webkit2gtk4.1-devel"}, []string{"webkit2gtk-4.1"})},
		}
	case "windows":
		return []requirement{{id: "webview2", name: "WebView2 runtime", group: GroupDesktop, required: true,
			detect: webView2, install: []Step{winget("Microsoft.EdgeWebView2Runtime")}}}
	}
	return nil
}

func gitInstall(on platform) []Step {
	switch on.os {
	case "darwin":
		return []Step{brew(on, "git")}
	case "windows":
		return []Step{winget("Git.Git")}
	}
	return linuxPackages(on, "Git", []string{"git"}, []string{"git"}, []string{"git"})
}

func goInstall(on platform, minimum string) []Step {
	switch on.os {
	case "darwin":
		return []Step{brew(on, "go")}
	case "windows":
		return []Step{winget("GoLang.Go")}
	}
	// Distribution packages usually lag the Go release Inkuna needs.
	return []Step{{Note: "Install Go " + minimum + " or later from https://go.dev/doc/install; distribution packages are often older."}}
}

func nodeInstall(on platform) []Step {
	switch on.os {
	case "darwin":
		return []Step{brew(on, "node")}
	case "windows":
		return []Step{winget("OpenJS.NodeJS.LTS")}
	}
	return []Step{{Note: "Install Node.js " + NodeMinimum + " or later, with npm, from https://nodejs.org/en/download (nvm or fnm keep it in your home directory); distribution packages are often older."}}
}

func taskInstall(on platform, binaries config.Binaries) []Step {
	switch on.os {
	case "darwin":
		return []Step{brew(on, "go-task")}
	case "windows":
		return []Step{winget("Task.Task")}
	}
	step := user("go", binaries.Go, "install", "github.com/go-task/task/v3/cmd/task@latest")
	step.Note = "This puts task in $(go env GOPATH)/bin, which must be on PATH."
	return []Step{step}
}

func githubInstall(on platform) []Step {
	switch on.os {
	case "darwin":
		return []Step{brew(on, "gh")}
	case "windows":
		return []Step{winget("GitHub.cli")}
	}
	const guide = "https://github.com/cli/cli/blob/trunk/docs/install_linux.md"
	switch on.packages {
	case "dnf":
		return []Step{admin("sudo", "dnf", "install", "-y", "gh")}
	case "pacman":
		return []Step{admin("sudo", "pacman", "-S", "--needed", "github-cli")}
	}
	// Debian and Ubuntu need GitHub's own apt repository for a current gh.
	return []Step{{Note: "Install GitHub CLI by following " + guide + "."}}
}

func npmInstall(binaries config.Binaries, pkg string) []Step {
	return []Step{user("npm", binaries.NPM, "install", "-g", pkg)}
}

// antigravityInstall names Google's own installer where no package manager
// has agy. It is a script piped into a shell, so Inkuna shows it and never
// runs it.
func antigravityInstall(on platform) []Step {
	switch on.os {
	case "darwin":
		return []Step{brew(on, "--cask", "antigravity-cli")}
	case "windows":
		return []Step{{Note: "Install Antigravity CLI by running its installer in PowerShell yourself: irm https://antigravity.google/cli/install.ps1 | iex"}}
	}
	return []Step{{Note: "Install Antigravity CLI by running its installer yourself: curl -fsSL https://antigravity.google/cli/install.sh | bash. It puts agy in ~/.local/bin, which must be on PATH."}}
}

// grokInstall names xAI's installer script. It is piped into a shell, so
// Inkuna shows it and never runs it.
func grokInstall(on platform) []Step {
	return []Step{{Note: grok.InstallNote(on.os)}}
}

// linuxPackages is the install command for the package manager found, or a
// note naming what to install when there is none Inkuna knows.
func linuxPackages(on platform, what string, apt, dnf, pacman []string) []Step {
	switch on.packages {
	case "apt-get":
		return []Step{admin(append([]string{"sudo", "apt-get", "install", "-y"}, apt...)...)}
	case "dnf":
		return []Step{admin(append([]string{"sudo", "dnf", "install", "-y"}, dnf...)...)}
	case "pacman":
		return []Step{admin(append([]string{"sudo", "pacman", "-S", "--needed"}, pacman...)...)}
	}
	return []Step{{Note: "Install " + what + " with your distribution's package manager."}}
}

// brew installs what the arguments name: a formula, or a cask after --cask.
func brew(on platform, args ...string) Step {
	command := append([]string{"brew", "install"}, args...)
	if on.armHomebrew {
		command = append([]string{"arch", "-arm64"}, command...)
	}
	return user("brew", command...)
}

func winget(id string) Step {
	return user("winget", "winget", "install", "--id", id, "--exact", "--source", "winget")
}

// user is a user-level command Inkuna may run once the user agrees. needs
// names its program for the phrase shown while it is not installed.
func user(needs string, argv ...string) Step { return Step{Command: argv, needs: needs} }

// admin is a command that needs administrator rights: shown, never run.
func admin(argv ...string) Step { return Step{Command: argv, Admin: true} }
