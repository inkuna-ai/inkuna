package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/antigravity"
	"github.com/inkuna-ai/inkuna/internal/domain"
)

// antigravityFolders are the folders agy reads a repository's own
// configuration from, in the working directory and each folder above it up to
// the repository's root.
var antigravityFolders = []string{".agents", ".agent", "_agents", "_agent"}

// antigravityExecutables are what in those folders makes agy start programs:
// MCP servers, hooks, and plugins, which can carry both.
var antigravityExecutables = []string{"mcp_config.json", "hooks.json", "plugins"}

// antigravityProviderSettings are the user's settings a worker keeps, because
// they say which account or service answers it. None of them grants anything.
var antigravityProviderSettings = []string{"gcp", "modelProvider"}

// antigravityTokenFiles hold the sign-in where there is no OS keychain.
var antigravityTokenFiles = []string{"antigravity-oauth-token-unified", "antigravity-oauth-token-unified-session"}

// prepareAntigravity gives an Antigravity call a directory of its own in
// place of the user's ~/.gemini, whose rules, hooks, plugins, and MCP servers
// would otherwise reach the worker: --settings overrides only settings.json.
// HOME is left alone, since the commands a step runs need the user's git and
// toolchain configuration. --gemini_dir is not documented; an agy that drops
// it refuses to start, so a worker never falls back to the user's setup.
//
// The returned function removes a directory made for this call alone.
func prepareAntigravity(request RunRequest) (RunRequest, func(), error) {
	none := func() {}
	if err := checkAntigravityRepository(request.WorkingDir); err != nil {
		return request, none, err
	}
	cleanup := none
	parent := ""
	if len(request.MCPServers) > 0 {
		// Never the temporary directory, which agy may let the model read:
		// the servers' configuration goes in here, secrets and all.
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
			return request, none, errors.New("an absolute directory for the Antigravity session is required")
		}
		request.geminiDir = filepath.Join(request.StateDir, "antigravity")
	} else {
		directory, err := os.MkdirTemp(parent, "inkuna-antigravity-")
		if err != nil {
			return request, none, fmt.Errorf("create the Antigravity directory: %w", err)
		}
		request.geminiDir = directory
		cleanup = func() { _ = os.RemoveAll(directory) }
	}
	if err := fillAntigravityDir(request.geminiDir); err != nil {
		cleanup()
		return request, none, err
	}
	removeServers, err := writeAntigravityServers(request.geminiDir, request.MCPServers)
	if err != nil {
		cleanup()
		return request, none, err
	}
	removeDirectory := cleanup
	return request, func() { removeServers(); removeDirectory() }, nil
}

// antigravityServerListing is where agy writes the tools of each server that
// started, one directory a server, before the model is asked anything.
func antigravityServerListing(directory string) string {
	return filepath.Join(directory, "antigravity-cli", "mcp")
}

// writeAntigravityServers gives a call its servers, and no others, in the
// file agy reads the user's from, which has no flag to name another. The file
// holds the servers' secrets, so only the user can read it and the returned
// function removes it. What an earlier call of the session left is removed
// first: a file a crash kept would start servers this call was not granted,
// and an old listing would pass for a server that did not start.
func writeAntigravityServers(directory string, servers []MCPServer) (func(), error) {
	none := func() {}
	target := filepath.Join(directory, "config")
	path := filepath.Join(target, "mcp_config.json")
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, fmt.Errorf("remove the last call's MCP configuration: %w", err)
	}
	if err := os.RemoveAll(antigravityServerListing(directory)); err != nil {
		return none, fmt.Errorf("remove the last call's MCP server listing: %w", err)
	}
	if len(servers) == 0 {
		return none, nil
	}
	data, err := json.Marshal(antigravityMCPConfig(servers))
	if err != nil {
		return none, fmt.Errorf("encode the MCP configuration: %w", err)
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		return none, fmt.Errorf("create the MCP configuration directory: %w", err)
	}
	if err := replaceIn(target, "mcp_config.json", func(path string) error { return os.WriteFile(path, data, 0o600) }); err != nil {
		return none, fmt.Errorf("write the MCP configuration: %w", err)
	}
	return func() { _ = os.Remove(path) }, nil
}

// antigravityMCPConfig is the mcp_config.json agy reads. A listed tool is
// allowed twice, by enabledTools here and by its permission rule
// (antigravityMCPRules).
func antigravityMCPConfig(servers []MCPServer) map[string]any {
	entries := make(map[string]any, len(servers))
	for _, server := range servers {
		entry := map[string]any{}
		if server.URL != "" {
			entry["serverUrl"] = server.URL
			if server.Bearer != "" {
				entry["headers"] = map[string]string{"Authorization": "Bearer " + server.Bearer}
			}
		} else {
			entry["command"], entry["args"] = server.Command[0], append([]string{}, server.Command[1:]...)
			if len(server.Env) > 0 {
				entry["env"] = server.Env
			}
		}
		if len(server.Tools) > 0 {
			entry["enabledTools"] = server.Tools
		}
		entries[server.Name] = entry
	}
	return map[string]any{"mcpServers": entries}
}

// antigravityMCPRules are the permission rules that allow the call's servers'
// tools; agy refuses a call to any other.
func antigravityMCPRules(servers []MCPServer) []string {
	rules := make([]string, 0, len(servers))
	for _, server := range servers {
		if len(server.Tools) == 0 {
			rules = append(rules, "mcp("+server.Name+"/*)")
			continue
		}
		for _, tool := range server.Tools {
			rules = append(rules, "mcp("+server.Name+"/"+tool+")")
		}
	}
	return rules
}

// antigravityMCPFailure reports a granted server that did not start. agy
// says nothing of it, in its stream or its log, and lets the model work
// without the server. It does wait for its servers before it sends the
// prompt, which is the first step it reports, so a server it has listed no
// tools of by then has none to give.
func antigravityMCPFailure(directory string, payload map[string]any, granted map[string]bool) (string, bool) {
	if payload["event"] != "step_update" {
		return "", false
	}
	for _, name := range slices.Sorted(maps.Keys(granted)) {
		if entries, err := os.ReadDir(filepath.Join(antigravityServerListing(directory), name)); err != nil || len(entries) == 0 {
			return fmt.Sprintf("MCP server %q did not start, or offers no tools. Antigravity does not say why: check that its command or URL works and that its secrets are right", name), true
		}
	}
	return "", false
}

// antigravitySignInTimeout bounds the check before a call. agy answers in
// well under a second.
const antigravitySignInTimeout = 15 * time.Second

// checkAntigravitySignIn stops a call agy could not make. Signed out, agy
// waits a minute for somebody to finish signing in before it fails. It is
// asked with the call's own directory and environment, so a sign-in that did
// not reach the worker is found too.
func (runtime *commandRuntime) checkAntigravitySignIn(ctx context.Context, request RunRequest, environment []string) error {
	ctx, cancel := context.WithTimeout(ctx, antigravitySignInTimeout)
	defer cancel()
	status, err := antigravity.AuthenticationStatus(ctx, antigravity.CLI{
		Binary: runtime.binary, Flags: []string{"--gemini_dir=" + request.geminiDir}, Directory: request.WorkingDir, Environment: environment,
	})
	switch {
	case err != nil:
		return fmt.Errorf("check the %s sign-in: %w", runtime.spec.Name, err)
	case status.Authenticated:
		return nil
	case status.SignedOut():
		return fmt.Errorf("%s is not signed in: sign in to Antigravity from Connections, or run agy login in a terminal", runtime.spec.Name)
	}
	return fmt.Errorf("%s cannot sign in: %s", runtime.spec.Name, redact(status.Detail))
}

// fillAntigravityDir puts in a worker's directory the little of the user's
// setup it needs to reach the model: the provider and the sign-in.
func fillAntigravityDir(directory string) error {
	target := filepath.Join(directory, "antigravity-cli")
	if err := os.MkdirAll(target, 0o700); err != nil {
		return fmt.Errorf("create the Antigravity directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find the Antigravity sign-in: %w", err)
	}
	source := filepath.Join(home, ".gemini", "antigravity-cli")
	settings, err := antigravityUserSettings(filepath.Join(source, "settings.json"))
	if err != nil {
		return err
	}
	if err := replaceIn(target, "settings.json", func(path string) error { return os.WriteFile(path, settings, 0o600) }); err != nil {
		return fmt.Errorf("write the Antigravity settings: %w", err)
	}
	for _, name := range antigravityTokenFiles {
		token := filepath.Join(source, name)
		if _, err := os.Stat(token); err != nil {
			continue
		}
		// Linked again each time, so a new sign-in reaches a session begun
		// under the last one.
		if err := replaceIn(target, name, func(path string) error { return os.Symlink(token, path) }); err != nil {
			return fmt.Errorf("link the Antigravity sign-in: %w", err)
		}
	}
	return nil
}

// replaceIn makes a file beside the one named and renames it into place,
// so a call that reads the file never finds half of it.
func replaceIn(directory, name string, create func(path string) error) error {
	scratch, err := os.MkdirTemp(directory, ".new-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	path := filepath.Join(scratch, name)
	if err := create(path); err != nil {
		return err
	}
	return os.Rename(path, filepath.Join(directory, name))
}

// antigravityUserSettings is the user's settings file with only
// antigravityProviderSettings kept. A file that cannot be read as JSON stops
// the call, which might otherwise run on another account than the user chose.
func antigravityUserSettings(path string) ([]byte, error) {
	kept := map[string]json.RawMessage{}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read the Antigravity settings: %w", err)
	}
	if len(strings.TrimSpace(string(data))) > 0 {
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(data, &settings); err != nil {
			return nil, fmt.Errorf("read the Antigravity settings in %s: %w", path, err)
		}
		for _, key := range antigravityProviderSettings {
			if value, ok := settings[key]; ok {
				kept[key] = value
			}
		}
	}
	return json.Marshal(kept)
}

// checkAntigravityRepository refuses a working directory whose repository
// would have agy start programs. agy starts a repository's MCP servers and
// runs its hooks without asking whether it is trusted, whatever the
// permission rules say, and has no switch against either.
func checkAntigravityRepository(directory string) error {
	for _, folder := range antigravitySearched(directory) {
		for _, path := range antigravityExecutablePaths(folder) {
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err == nil && info.IsDir() {
				if entries, err := os.ReadDir(path); err == nil && len(entries) == 0 {
					continue
				}
			}
			return fmt.Errorf("an Antigravity worker cannot run here: agy would start the MCP servers, hooks, or plugins in %s, outside the step's permissions. Remove it, or run the step on another runtime", path)
		}
	}
	return nil
}

// antigravitySearched lists the folders agy looks for configuration in: the
// working directory and those above it up to the repository's root, or the
// working directory alone outside a repository.
func antigravitySearched(directory string) []string {
	directory = filepath.Clean(directory)
	var folders []string
	for current := directory; ; current = filepath.Dir(current) {
		folders = append(folders, current)
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return folders
		}
		if filepath.Dir(current) == current {
			return []string{directory}
		}
	}
}

// antigravityExecutablePaths lists where in one folder agy finds programs to
// start.
func antigravityExecutablePaths(directory string) []string {
	paths := make([]string, 0, len(antigravityFolders)*len(antigravityExecutables))
	for _, folder := range antigravityFolders {
		for _, name := range antigravityExecutables {
			paths = append(paths, filepath.Join(directory, folder, name))
		}
	}
	return paths
}

// antigravityDenials reads the calls agy refused for lack of permission. A
// refused call is a tool step that ends in ERROR, with what it was called
// with. The final result also lists the kinds of action that needed an
// approval nobody could give, without their targets, so those stand in only
// for a step whose wording is no longer recognized (mergeDenials).
func antigravityDenials(payload map[string]any) []domain.PermissionDenial {
	switch payload["event"] {
	case "step_update":
		update, _ := payload["step_update"].(map[string]any)
		info, _ := update["tool_info"].(map[string]any)
		if stringField(update, "step_type") != "tool" || stringField(update, "state") != "ERROR" ||
			!strings.HasPrefix(antigravityToolError(info["error"]), "permission check failed") {
			return nil
		}
		tool := antigravityDeniedTool(firstNonEmptyText(stringField(update, "tool_name"), stringField(info, "name")))
		if tool == "" {
			return nil
		}
		target := antigravityToolDetail(info["parameters"])
		denial := domain.PermissionDenial{Tool: tool, Detail: redact(truncate(target, 300))}
		if tool == "Bash" {
			denial.Command = askableCommand(target)
		}
		return []domain.PermissionDenial{denial}
	case "result":
		result, _ := payload["result"].(map[string]any)
		entries, _ := result["denied_actions"].([]any)
		var denials []domain.PermissionDenial
		for _, raw := range entries {
			entry, _ := raw.(map[string]any)
			if tool := antigravityDeniedTool(stringField(entry, "action")); tool != "" {
				denials = append(denials, domain.PermissionDenial{Tool: tool})
			}
		}
		return denials
	}
	return nil
}

// antigravityDeniedTool names agy's command and edit tools as Claude Code
// does, which is how the rest of Inkuna tells a command a person can approve
// and an edit only the step's permission allows.
func antigravityDeniedTool(name string) string {
	switch name = strings.TrimSpace(name); name {
	case "run_command", "command", "unsandboxed":
		return "Bash"
	case "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "sed_file", "notebook_edit":
		return "Edit"
	default:
		return name
	}
}

// mergeDenials adds the refused calls one event reported to those before it.
// Claude Code's one list replaces what came before. Antigravity and Grok
// report one at a time, and a denial that names no target is dropped when one
// of the same tool does.
func mergeDenials(kind domain.Runtime, before, reported []domain.PermissionDenial) []domain.PermissionDenial {
	if kind != domain.RuntimeAntigravity && kind != domain.RuntimeGrok {
		return reported
	}
	for _, denial := range reported {
		known := slices.ContainsFunc(before, func(other domain.PermissionDenial) bool {
			return other == denial || denial.Detail == "" && other.Tool == denial.Tool
		})
		if !known {
			before = append(before, denial)
		}
	}
	return before
}
