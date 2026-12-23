package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
)

// agyWithServers is a fake agy that is signed in, finds its directory, and
// then runs script with it in $g.
func agyWithServers(t *testing.T, script string) string {
	t.Helper()
	return fakecli.Write(t, filepath.Join(t.TempDir(), "fake-agy"), "#!/bin/sh\n"+
		"case \"$*\" in *'login --status') exit 0;; esac\n"+
		"for a in \"$@\"; do case \"$a\" in --gemini_dir=*) g=\"${a#--gemini_dir=}\";; esac; done\n"+script)
}

const (
	agyFirstStep = `echo '{"event":"step_update","step_update":{"step_type":"user_input","state":"DONE"}}'` + "\n"
	agySucceeds  = `echo '{"event":"result","result":{"status":"SUCCESS","response":"{\"status\":\"completed\"}"}}'` + "\n"
)

// antigravityRequest is grantedRequest for a step's own worker.
func antigravityRequest(t *testing.T) RunRequest {
	t.Helper()
	root := t.TempDir()
	request := grantedRequest()
	request.WorkingDir, request.MCPDir = t.TempDir(), filepath.Join(root, "mcp")
	request.Resumable, request.StateDir = true, filepath.Join(root, "sessions", "step")
	request.Budget = domain.Budget{WallTimeSeconds: 25, MaxOutputBytes: 1 << 20}
	return request
}

func discard(domain.RunEvent) error { return nil }

func TestAntigravityStartsWithOnlyTheGrantedServers(t *testing.T) {
	t.Parallel()
	seen := t.TempDir()
	record := func(name string) string { return filepath.Join(seen, name) }
	binary := agyWithServers(t, "echo \"$*\" > '"+record("args")+"'\nenv > '"+record("env")+"'\n"+
		"cp \"$g/config/mcp_config.json\" '"+record("config")+"'\n"+
		"[ -n \"$(find \"$g/config/mcp_config.json\" -perm 600)\" ] && echo private > '"+record("mode")+"'\n"+
		"[ -e \"$g/antigravity-cli/mcp\" ] && touch '"+record("stale")+"'\n"+
		"for s in docs-search linear; do mkdir -p \"$g/antigravity-cli/mcp/$s\"; echo '{}' > \"$g/antigravity-cli/mcp/$s/search.json\"; done\n"+
		agyFirstStep+agySucceeds)
	request := antigravityRequest(t)
	directory := filepath.Join(request.StateDir, "antigravity")
	file := filepath.Join(directory, "config", "mcp_config.json")
	// What a crash left behind would start a server this call has no grant
	// for, and pass for one that started.
	for _, path := range []string{file, filepath.Join(antigravityServerListing(directory), "linear", "old.json")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"mcpServers":{"notes":{"command":"notes"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewAntigravity(binary).Start(t.Context(), request, discard); err != nil {
		t.Fatal(err)
	}

	var config map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(readRecord(t, record("config"))), &config); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(config)
	want := `{"mcpServers":{"docs-search":{"args":["--stdio"],"command":"docs-mcp","enabledTools":["search","read_page"],"env":{"DOCS_TOKEN":"docs-secret"}},` +
		`"linear":{"headers":{"Authorization":"Bearer lin-secret"},"serverUrl":"https://mcp.linear.app/mcp"}}}`
	if string(encoded) != want {
		t.Fatalf("configuration = %s\nwant %s", encoded, want)
	}
	if goruntime.GOOS != "windows" && readRecord(t, record("mode")) != "private\n" {
		t.Fatal("only the user may read the configuration")
	}
	if _, err := os.Stat(record("stale")); err == nil {
		t.Fatal("an earlier call's server listing was left for this one")
	}
	args, environment := readRecord(t, record("args")), readRecord(t, record("env"))
	for _, secret := range []string{"docs-secret", "lin-secret"} {
		if strings.Contains(args, secret) || strings.Contains(environment, secret) {
			t.Fatalf("%s reached agy's command line or environment", secret)
		}
	}
	for _, rule := range []string{"mcp(docs-search/search)", "mcp(docs-search/read_page)", "mcp(linear/*)", "command(*)"} {
		if !strings.Contains(args, `"`+rule+`"`) {
			t.Errorf("no rule %s in %s", rule, args)
		}
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the configuration must be removed when the call ends: %v", err)
	}
	if entries, _ := os.ReadDir(request.WorkingDir); len(entries) != 0 {
		t.Fatalf("something was written in the worktree: %v", entries)
	}
}

func TestAntigravityMCPRulesKeepTheConfigurationFromTheModel(t *testing.T) {
	t.Parallel()
	request := antigravityRequest(t)
	request.geminiDir = filepath.Join(request.StateDir, "antigravity")
	var settings struct {
		Permissions struct{ Allow, Deny []string }
	}
	if err := json.Unmarshal([]byte(antigravitySettings(request)), &settings); err != nil {
		t.Fatal(err)
	}
	if want := "read_file(" + filepath.Join(request.geminiDir, "config") + ")"; !slices.Contains(settings.Permissions.Deny, want) {
		t.Fatalf("deny = %v, want %s", settings.Permissions.Deny, want)
	}
}

func TestAntigravityNamesTheMCPToolItCalled(t *testing.T) {
	t.Parallel()
	payload := map[string]any{"event": "step_update", "step_update": map[string]any{
		"step_type": "tool", "state": "ACTIVE", "tool_name": "call_mcp_tool",
		"tool_info": map[string]any{"name": "call_mcp_tool", "parameters": map[string]any{"ServerName": "docs-search", "ToolName": "search", "Arguments": map[string]any{}}},
	}}
	if got := classify(domain.RuntimeAntigravity, payload).summary; !strings.Contains(got, "docs-search/search") {
		t.Fatalf("summary = %q", got)
	}
}

func TestAntigravityCallStopsWhenAGrantedServerDidNotStart(t *testing.T) {
	t.Parallel()
	// Only one of the two is listed, and agy reports nothing of the other.
	binary := agyWithServers(t, "mkdir -p \"$g/antigravity-cli/mcp/docs-search\"; echo '{}' > \"$g/antigravity-cli/mcp/docs-search/search.json\"\n"+
		`echo '{"event":"init","init":{"model":"gemini-helium"}}'`+"\n"+agyFirstStep+"exec sleep 30\n")
	request := antigravityRequest(t)
	started := time.Now()
	_, err := NewAntigravity(binary).Start(t.Context(), request, discard)
	if err == nil || !strings.Contains(err.Error(), `MCP server "linear" did not start`) {
		t.Fatalf("the call must stop and say which server failed: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 15*time.Second {
		t.Fatalf("the call ran on without its server: %s", elapsed)
	}
	if _, err := os.Stat(filepath.Join(request.StateDir, "antigravity", "config", "mcp_config.json")); !os.IsNotExist(err) {
		t.Fatalf("the configuration must be removed: %v", err)
	}
}

func TestAntigravityNeverGivesACallBothSecretsAndCommands(t *testing.T) {
	t.Parallel()
	agy := NewAntigravity("agy").(*commandRuntime)
	request := antigravityRequest(t)
	request.Commands = [][]string{{"go", "test", "./..."}}
	if _, _, err := agy.prepareMCP(request); err == nil || !strings.Contains(err.Error(), "cannot also run commands") {
		t.Fatalf("a step with commands must not be given a server's secret: %v", err)
	}
	open := request
	open.MCPServers = []MCPServer{{Name: "docs-search", Command: []string{"docs-mcp"}}}
	if _, _, err := agy.prepareMCP(open); err != nil {
		t.Fatalf("a server with no secret may join commands: %v", err)
	}

	// A command approved earlier is dropped, so the rules still deny them all.
	request.Commands, request.Grants = nil, []domain.PermissionGrant{{Command: "make lint"}}
	prepared, _, err := agy.prepareMCP(request)
	if err != nil {
		t.Fatal(err)
	}
	if settings := antigravitySettings(prepared); strings.Contains(settings, "make lint") || !strings.Contains(settings, `"command(*)"`) {
		t.Fatalf("settings = %s", settings)
	}
	if len(request.Grants) != 1 {
		t.Fatal("the caller's grants were changed")
	}

	// And a refused one is not offered for approval, which could not help.
	binary := agyWithServers(t, "for s in docs-search linear; do mkdir -p \"$g/antigravity-cli/mcp/$s\"; echo '{}' > \"$g/antigravity-cli/mcp/$s/search.json\"; done\n"+
		`echo '{"event":"step_update","step_update":{"step_type":"tool","state":"ERROR","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"make lint"},"error":{"type":"TOOL_ERROR","message":"permission check failed for command"}}}}'`+"\n"+agySucceeds)
	result, err := NewAntigravity(binary).Start(t.Context(), request, discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Denials) != 1 || result.Denials[0].Detail != "make lint" {
		t.Fatalf("the refused command must still be reported: %+v", result.Denials)
	}
	if grant, ok := GrantFor(result.Denials[0]); ok {
		t.Fatalf("approval was offered for %+v", grant)
	}
}

func TestAntigravityRefusesServersItCannotKeepApart(t *testing.T) {
	t.Parallel()
	agy := NewAntigravity("agy").(*commandRuntime)
	request := antigravityRequest(t)
	request.UserServers = []UserServer{{Name: "notes"}}
	if _, _, err := agy.prepareMCP(request); err == nil || !strings.Contains(err.Error(), "your own MCP servers") {
		t.Fatalf("the user's own servers must be refused: %v", err)
	}
	request = antigravityRequest(t)
	request.MCPDir = "relative"
	if _, _, err := prepareAntigravity(request); err == nil {
		t.Fatal("servers need an absolute directory for their configuration")
	}
	// A call nothing resumes keeps its secrets out of the temporary directory.
	request = antigravityRequest(t)
	request.Resumable, request.StateDir = false, ""
	prepared, cleanup, err := prepareAntigravity(request)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(prepared.geminiDir) != request.MCPDir {
		t.Fatalf("directory = %s, want one in %s", prepared.geminiDir, request.MCPDir)
	}
	cleanup()
	if entries, _ := os.ReadDir(request.MCPDir); len(entries) != 0 {
		t.Fatalf("the call left %v", entries)
	}
}
