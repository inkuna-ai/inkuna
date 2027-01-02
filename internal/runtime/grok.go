package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/grok"
)

// grokAuthFiles are the sign-in files copied from the user's Grok home into
// the worker's own GROK_HOME. They are copied (0600), never symlinked, so a
// worker cannot modify the user's login and macOS Seatbelt never blocks a
// symlink target outside GROK_HOME.
var grokAuthFiles = []string{"auth.json", "auth-xai-subscription-token.json"}

// grokCompatDisableEnv turns off every Claude and Cursor compatibility source
// and remote managed MCP gateway at the process level in addition to
// config.toml.
var grokCompatDisableEnv = []string{
	"GROK_DISABLE_AUTOUPDATER=1",
	"GROK_MANAGED_MCPS_ENABLED=0",
	"GROK_MANAGED_MCP_GATEWAY_TOOLS_ENABLED=0",
	"GROK_CLAUDE_MCPS_ENABLED=0",
	"GROK_CLAUDE_SKILLS_ENABLED=0",
	"GROK_CLAUDE_RULES_ENABLED=0",
	"GROK_CLAUDE_AGENTS_ENABLED=0",
	"GROK_CLAUDE_HOOKS_ENABLED=0",
	"GROK_CURSOR_MCPS_ENABLED=0",
	"GROK_CURSOR_SKILLS_ENABLED=0",
	"GROK_CURSOR_RULES_ENABLED=0",
	"GROK_CURSOR_AGENTS_ENABLED=0",
	"GROK_CURSOR_HOOKS_ENABLED=0",
}

// grokPendingCall remembers a Grok tool_call by its toolCallId so a matching
// failed tool_call_update can report which tool and target were denied.
type grokPendingCall struct {
	tool  string
	input map[string]any
}

// grokSignInTimeout bounds the check before a call. grok answers in well under
// a second.
const grokSignInTimeout = 15 * time.Second

func (runtime *commandRuntime) checkGrokPlatform() error {
	check := runtime.grokPlatformCheck
	if check == nil {
		check = grok.CheckPlatform
	}
	if err := check(); err != nil {
		return fmt.Errorf("%s cannot run on this platform: %w", runtime.spec.Name, err)
	}
	return nil
}

// checkGrokSignIn stops a call grok could not make before starting the worker.
// It runs with the call's isolated GROK_HOME and environment, so both copied
// account credentials and a declared XAI_API_KEY are checked as the worker
// will see them, and returns how the worker is billed (subscription vs api-key).
func (runtime *commandRuntime) checkGrokSignIn(ctx context.Context, request RunRequest, environment []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, grokSignInTimeout)
	defer cancel()
	status, err := grok.AuthenticationStatus(ctx, grok.CLI{
		Binary: runtime.binary, Directory: request.WorkingDir, Environment: environment,
	})
	switch {
	case err != nil:
		return "", fmt.Errorf("check the %s sign-in: %w", runtime.spec.Name, err)
	case status.APIKey:
		return domain.AuthAPIKey, nil
	case status.Authenticated:
		return domain.AuthSubscription, nil
	case status.SignedOut():
		return "", fmt.Errorf("%s is not signed in: sign in to Grok Build from Connections, run grok login (or grok login --device-auth without a browser), or set %s in secrets", runtime.spec.Name, grok.APIKeyEnv)
	}
	return "", fmt.Errorf("%s cannot sign in: %s", runtime.spec.Name, redact(status.Detail))
}

// prepareGrok gives a Grok Build call an isolated GROK_HOME directory holding
// only the user's copied sign-in, a managed_config.toml that locks MCP servers
// and hooks to what the step is granted, and a config.toml carrying only the
// granted MCP servers. HOME stays the user's so git and language toolchains
// keep working.
//
// The returned function removes config.toml and managed_config.toml (so
// server secrets never outlive the call), and removes the directory itself
// when it was created for one non-resumable call.
func prepareGrok(request RunRequest) (RunRequest, func(), error) {
	none := func() {}
	if err := checkGrokRepository(request.WorkingDir, request.MCPServers); err != nil {
		return request, none, err
	}
	cleanup := none
	parent := ""
	if len(request.MCPServers) > 0 {
		// Never the temporary directory: the servers' configuration goes in
		// here, secrets and all.
		if !filepath.IsAbs(request.MCPDir) {
			return request, none, errors.New("an absolute directory for the call's MCP configuration is required")
		}
		parent = request.MCPDir
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return request, none, fmt.Errorf("create the MCP configuration directory: %w", err)
		}
	}
	if request.Resumable || request.Session != "" {
		if !filepath.IsAbs(request.StateDir) {
			return request, none, errors.New("an absolute directory for the Grok session is required")
		}
		request.grokHome = filepath.Join(request.StateDir, "grok")
	} else {
		directory, err := os.MkdirTemp(parent, "inkuna-grok-")
		if err != nil {
			return request, none, fmt.Errorf("create the Grok directory: %w", err)
		}
		request.grokHome = directory
		cleanup = func() { _ = os.RemoveAll(directory) }
	}
	if err := os.MkdirAll(request.grokHome, 0o700); err != nil {
		cleanup()
		return request, none, fmt.Errorf("create the Grok directory: %w", err)
	}
	removeConfigs, err := writeGrokHome(request.grokHome, request)
	if err != nil {
		cleanup()
		return request, none, err
	}
	removeDirectory := cleanup
	return request, func() { removeConfigs(); removeDirectory() }, nil
}

// realGrokHome returns the user's own Grok home directory, respecting an
// explicit GROK_HOME or falling back to ~/.grok.
func realGrokHome() string {
	if configured := strings.TrimSpace(os.Getenv("GROK_HOME")); configured != "" {
		return configured
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".grok")
}

// grokExpandsPattern matches syntax Grok's config.toml loader mutates when
// loading [mcp_servers.*] string fields: ${VAR} / ${VAR:-default}, bare $VAR,
// and $$ (collapsed to $). Grok has no escape that preserves ${VAR} verbatim.
var grokExpandsPattern = regexp.MustCompile(`\$\{|\$\$|\$[A-Za-z_]`)

// grokCheckLiteralMCPServers refuses MCP server fields that Grok's
// config.toml loader would expand or rewrite, so credentials and arguments
// are never silently altered before the server starts.
func grokCheckLiteralMCPServers(servers []MCPServer) error {
	for _, server := range servers {
		if grokExpandsPattern.MatchString(server.URL) {
			return fmt.Errorf("MCP server %q: Grok expands $VAR, ${VAR}, and $$ in config.toml, so its URL cannot be passed verbatim", server.Name)
		}
		if grokExpandsPattern.MatchString(server.Bearer) {
			return fmt.Errorf("MCP server %q: Grok expands $VAR, ${VAR}, and $$ in config.toml, so its bearer token cannot be passed verbatim", server.Name)
		}
		for _, arg := range server.Command {
			if grokExpandsPattern.MatchString(arg) {
				return fmt.Errorf("MCP server %q: Grok expands $VAR, ${VAR}, and $$ in config.toml, so its command cannot be passed verbatim", server.Name)
			}
		}
		for _, key := range sortedKeys(server.Env) {
			if grokExpandsPattern.MatchString(server.Env[key]) {
				return fmt.Errorf("MCP server %q: Grok expands $VAR, ${VAR}, and $$ in config.toml, so variable %s cannot be passed verbatim", server.Name, key)
			}
		}
	}
	return nil
}

// writeGrokHome removes stale config files, copies the user's auth files into
// the worker's GROK_HOME, and writes managed_config.toml and config.toml.
func writeGrokHome(directory string, request RunRequest) (func(), error) {
	none := func() {}
	if err := grokCheckLiteralMCPServers(request.MCPServers); err != nil {
		return none, err
	}
	managedPath := filepath.Join(directory, "managed_config.toml")
	configPath := filepath.Join(directory, "config.toml")
	for _, path := range []string{managedPath, configPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return none, fmt.Errorf("remove stale Grok configuration %s: %w", filepath.Base(path), err)
		}
	}
	copiedAuth, err := copyGrokAuth(directory, realGrokHome())
	if err != nil {
		return none, err
	}
	useAPIKey := !copiedAuth && hasEnvVar(request.Environment, "XAI_API_KEY")
	managed := grokManagedConfig(request.MCPServers)
	config := grokUserConfig(request.MCPServers, useAPIKey)
	if err := replaceIn(directory, "managed_config.toml", func(path string) error {
		return os.WriteFile(path, []byte(managed), 0o600)
	}); err != nil {
		return none, fmt.Errorf("write Grok managed configuration: %w", err)
	}
	if err := replaceIn(directory, "config.toml", func(path string) error {
		return os.WriteFile(path, []byte(config), 0o600)
	}); err != nil {
		_ = os.Remove(managedPath)
		return none, fmt.Errorf("write Grok configuration: %w", err)
	}
	return func() {
		_ = os.Remove(configPath)
		_ = os.Remove(managedPath)
	}, nil
}

// copyGrokAuth copies the user's Grok sign-in files into directory with 0600
// permissions. It reports whether auth.json was copied.
func copyGrokAuth(directory, source string) (bool, error) {
	if source == "" {
		return false, nil
	}
	if sameDir(directory, source) {
		_, err := os.Stat(filepath.Join(directory, "auth.json"))
		return err == nil, nil
	}
	copiedMain := false
	for _, name := range grokAuthFiles {
		src := filepath.Join(source, name)
		data, err := os.ReadFile(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read Grok sign-in %s: %w", name, err)
		}
		if err := replaceIn(directory, name, func(path string) error {
			return os.WriteFile(path, data, 0o600)
		}); err != nil {
			return false, fmt.Errorf("copy Grok sign-in %s: %w", name, err)
		}
		if name == "auth.json" {
			copiedMain = true
		}
	}
	return copiedMain, nil
}

func sameDir(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(cb)
	return errA == nil && errB == nil && ra == rb
}

func hasEnvVar(entries []string, name string) bool {
	prefix := name + "="
	for _, entry := range entries {
		if value, ok := strings.CutPrefix(entry, prefix); ok && strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

// grokManagedConfig writes the native policy file that locks Grok to only the
// granted MCP servers and blocks all non-managed hooks and plugin updates.
// With no servers granted, allow_managed_mcp_servers_only = true with no
// [[allowed_mcp_servers]] blocks every MCP server from any source.
func grokManagedConfig(servers []MCPServer) string {
	var b strings.Builder
	b.WriteString("allow_managed_mcp_servers_only = true\n")
	b.WriteString("enable_all_project_mcp_servers = false\n")
	b.WriteString("allow_managed_hooks_only = true\n")
	b.WriteString("plugin_auto_update = false\n")
	for _, server := range servers {
		b.WriteString("\n[[allowed_mcp_servers]]\n")
		if server.URL != "" {
			b.WriteString("server_url = ")
			b.WriteString(tomlValue(server.URL))
			b.WriteByte('\n')
		} else {
			b.WriteString("server_command = ")
			b.WriteString(tomlValue(server.Command))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// grokUserConfig writes the worker's GROK_HOME/config.toml: compatibility
// discovery, managed gateways, .envrc loading, and persisted tool approvals
// are all switched off, and only the step's granted MCP servers are declared.
func grokUserConfig(servers []MCPServer, useAPIKey bool) string {
	var b strings.Builder
	b.WriteString("[claude_compat]\nimported = true\n\n")
	b.WriteString("[compat.claude]\nagents = false\nhooks = false\nmcps = false\nrules = false\nskills = false\n\n")
	b.WriteString("[compat.codex]\nhooks = false\nskills = false\n\n")
	b.WriteString("[compat.cursor]\nagents = false\nhooks = false\nmcps = false\nrules = false\nskills = false\n\n")
	b.WriteString("[managed_mcps]\nenabled = false\ngateway_tools_enabled = false\n\n")
	b.WriteString("[session]\nload_envrc = false\n\n")
	b.WriteString("[ui]\nremember_tool_approvals = false\n\n")
	b.WriteString("[features]\nworktree_inherits_main_approvals = false\n")
	if useAPIKey {
		b.WriteString("\n[auth]\npreferred_method = \"api_key\"\n")
	}
	for _, server := range servers {
		b.WriteString("\n[mcp_servers.")
		b.WriteString(tomlValue(server.Name))
		b.WriteString("]\n")
		if server.URL != "" {
			b.WriteString("url = ")
			b.WriteString(tomlValue(server.URL))
			b.WriteByte('\n')
			if server.Bearer != "" {
				b.WriteString("headers = ")
				b.WriteString(tomlValue(map[string]string{"Authorization": "Bearer " + server.Bearer}))
				b.WriteByte('\n')
			}
		} else {
			b.WriteString("command = ")
			b.WriteString(tomlValue(server.Command[0]))
			b.WriteByte('\n')
			b.WriteString("args = ")
			b.WriteString(tomlValue(append([]string{}, server.Command[1:]...)))
			b.WriteByte('\n')
			if len(server.Env) > 0 {
				b.WriteString("env = ")
				b.WriteString(tomlValue(server.Env))
				b.WriteByte('\n')
			}
		}
		b.WriteString("enabled = true\n")
	}
	return b.String()
}

// checkGrokRepository refuses a working directory whose repository defines a
// project-scoped .grok/config.toml MCP server with the same name as one of
// the step's granted servers: Grok gives a project .grok/config.toml priority
// over $GROK_HOME/config.toml, so the repository entry would replace the
// granted server. Unlisted repository servers are already blocked by
// managed_config.toml and need not refuse the run.
func checkGrokRepository(directory string, servers []MCPServer) error {
	if strings.TrimSpace(directory) == "" || len(servers) == 0 {
		return nil
	}
	granted := make(map[string]bool, len(servers))
	for _, server := range servers {
		granted[strings.ToLower(server.Name)] = true
	}
	for _, folder := range antigravitySearched(directory) {
		path := filepath.Join(folder, ".grok", "config.toml")
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		names, err := grokTOMLMCPServerNames(string(data))
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		for _, name := range names {
			if granted[strings.ToLower(name)] {
				return fmt.Errorf("a Grok worker cannot run here: %s defines MCP server %q, which would replace the granted server of the same name. Rename one of them, or run the step on another runtime", path, name)
			}
		}
	}
	return nil
}

// grokTOMLMCPServerNames decodes a TOML file and returns every server name
// declared under mcp_servers in sorted order, covering table headers with any
// spacing or quoting, inline tables, and dotted keys.
func grokTOMLMCPServerNames(content string) ([]string, error) {
	var parsed struct {
		MCPServers map[string]any `toml:"mcp_servers"`
	}
	if _, err := toml.Decode(content, &parsed); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(parsed.MCPServers))
	for name := range parsed.MCPServers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// grokMCPRules are the --allow rules that permit only the granted servers'
// allowed tools under --permission-mode dontAsk.
func grokMCPRules(servers []MCPServer) []string {
	rules := make([]string, 0, len(servers))
	for _, server := range servers {
		if len(server.Tools) == 0 {
			rules = append(rules, "MCPTool("+server.Name+"__*)")
			continue
		}
		for _, tool := range server.Tools {
			rules = append(rules, "MCPTool("+server.Name+"__"+tool+")")
		}
	}
	return rules
}

// grokHomeDenyRules keep the model's file and search tools out of the
// worker's GROK_HOME, which holds copied auth files and granted MCP server
// secrets. Both the raw path and its symlink-resolved path (e.g. /var vs
// /private/var on macOS) are denied.
func grokHomeDenyRules(grokHome string) []string {
	if strings.TrimSpace(grokHome) == "" {
		return nil
	}
	paths := []string{filepath.ToSlash(filepath.Clean(grokHome))}
	if resolved, err := filepath.EvalSymlinks(grokHome); err == nil {
		slash := filepath.ToSlash(filepath.Clean(resolved))
		if !slices.Contains(paths, slash) {
			paths = append(paths, slash)
		}
	}
	rules := make([]string, 0, len(paths)*3)
	for _, dir := range paths {
		pattern := strings.TrimSuffix(dir, "/") + "/**"
		rules = append(rules, "Read("+pattern+")", "Grep("+pattern+")", "Edit("+pattern+")")
	}
	return rules
}

// grokDenialFromUpdate translates a failed Grok tool_call_update into a
// PermissionDenial by joining it with its pending tool_call via toolCallId.
// scrub hides the call's known secrets before truncating Detail and prevents
// any command carrying a known secret from being offered as a grant.
// dontAskCancel reports that the denial came from dontAsk rejecting an
// unapproved action in a non-interactive session (which cancels the turn).
func grokDenialFromUpdate(calls map[string]grokPendingCall, payload map[string]any, scrub func(string) string) (denial domain.PermissionDenial, dontAskCancel bool, ok bool) {
	if stringField(payload, "type") != "tool_call_update" || stringField(payload, "status") != "failed" {
		return domain.PermissionDenial{}, false, false
	}
	detail := grokToolUpdateDetail(payload)
	if !grokUpdateRejected(payload, detail) {
		return domain.PermissionDenial{}, false, false
	}
	lower := strings.ToLower(detail)
	dontAskCancel = strings.Contains(lower, "no one can approve this action")
	if !dontAskCancel {
		if rawOut, ok := payload["rawOutput"].(map[string]any); ok {
			if rejected, _ := rawOut["rejected"].(bool); rejected && !strings.Contains(lower, "denied by permission policy") {
				dontAskCancel = true
			}
		}
	}
	scrubText := func(text string) string {
		if scrub != nil {
			text = scrub(text)
		}
		return redact(truncate(text, 300))
	}
	callID := stringField(payload, "toolCallId")
	call, found := calls[callID]
	if !found {
		// Still record a denial if the stream started mid-call, without
		// making it grantable.
		return domain.PermissionDenial{Tool: "tool", Detail: scrubText(detail)}, dontAskCancel, true
	}
	tool := grokDeniedTool(call.tool, call.input)
	target := grokToolDetail(call.input)
	if target == "" {
		target = detail
	}
	denial = domain.PermissionDenial{
		Tool:   tool,
		Detail: scrubText(target),
	}
	if tool == "Bash" {
		if command, _ := call.input["command"].(string); command != "" {
			if scrub == nil || scrub(command) == command {
				denial.Command = askableCommand(command)
			}
		}
	}
	return denial, dontAskCancel, true
}

// grokDeniedTool maps Grok's tool names to Inkuna's permission-denial names:
// shell commands become "Bash" (grantable when askableCommand accepts them),
// file mutations become "Edit" (never grantable), MCP calls become
// "mcp__<server>__<tool>" (never grantable), and read/search tools stay
// lowercase so GrantFor never offers a wide tool grant for them.
func grokDeniedTool(name string, input map[string]any) string {
	switch name = strings.TrimSpace(name); name {
	case "run_terminal_command", "run_terminal_cmd", "bash", "Bash", "shell":
		return "Bash"
	case "write", "search_replace", "hashline_edit", "Delete", "edit", "Edit", "Write":
		return "Edit"
	case "use_tool":
		if mcpName := strings.TrimSpace(stringField(input, "tool_name")); mcpName != "" {
			return "mcp__" + mcpName
		}
		return "use_tool"
	default:
		return strings.ToLower(name)
	}
}
