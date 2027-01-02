package runtime

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/domain"
	"github.com/inkuna-ai/inkuna/internal/testutil/fakecli"
)

const grokWhoamiOK = `if [ "$1" = whoami ]; then printf '%s\n' '{"status":"authenticated","isAuthenticated":true}'; exit 0; fi` + "\n"

const grokSucceeds = `echo '{"type":"text","data":"{\"status\":\"completed\"}"}'` + "\n" +
	`echo '{"type":"end","stopReason":"end_turn","sessionId":"grok-sess-1","usage":{"input_tokens":10,"output_tokens":5},"num_turns":1}'` + "\n"

func grokRequest(t *testing.T) RunRequest {
	t.Helper()
	root := t.TempDir()
	request := grantedRequest()
	request.WorkingDir, request.MCPDir = t.TempDir(), filepath.Join(root, "mcp")
	request.Resumable, request.StateDir = true, filepath.Join(root, "sessions", "step")
	request.Budget = domain.Budget{WallTimeSeconds: 25, MaxOutputBytes: 1 << 20}
	return request
}

func TestGrokStartsWithOnlyTheGrantedServers(t *testing.T) {
	t.Parallel()
	seen := t.TempDir()
	record := func(name string) string { return filepath.Join(seen, name) }
	script := "#!/bin/sh\n" +
		grokWhoamiOK +
		"cat > /dev/null\n" +
		"printf '%s\\n' \"$@\" > '" + record("args") + "'\n" +
		"env > '" + record("env") + "'\n" +
		"cp \"$GROK_HOME/managed_config.toml\" '" + record("managed") + "'\n" +
		"cp \"$GROK_HOME/config.toml\" '" + record("config") + "'\n" +
		"[ -n \"$(find \"$GROK_HOME/config.toml\" -perm 600)\" ] && echo private > '" + record("mode") + "'\n" +
		grokSucceeds
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "fake-grok"), script)

	request := grokRequest(t)
	directory := filepath.Join(request.StateDir, "grok")
	// What a crash left behind would start a server this call has no grant for.
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	staleConfig := filepath.Join(directory, "config.toml")
	if err := os.WriteFile(staleConfig, []byte("[mcp_servers.stale]\ncommand = \"/bin/echo\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewGrok(binary).Start(t.Context(), request, discard); err != nil {
		t.Fatal(err)
	}

	managed := readRecord(t, record("managed"))
	for _, want := range []string{
		"allow_managed_mcp_servers_only = true",
		"enable_all_project_mcp_servers = false",
		"allow_managed_hooks_only = true",
		"plugin_auto_update = false",
		`server_command = ["docs-mcp","--stdio"]`,
		`server_url = "https://mcp.linear.app/mcp"`,
	} {
		if !strings.Contains(managed, want) {
			t.Errorf("managed_config.toml missing %q:\n%s", want, managed)
		}
	}

	config := readRecord(t, record("config"))
	for _, want := range []string{
		"[claude_compat]\nimported = true",
		"[compat.claude]\nagents = false\nhooks = false\nmcps = false\nrules = false\nskills = false",
		"[compat.codex]\nhooks = false\nskills = false",
		"[compat.cursor]\nagents = false\nhooks = false\nmcps = false\nrules = false\nskills = false",
		"[managed_mcps]\nenabled = false\ngateway_tools_enabled = false",
		"[session]\nload_envrc = false",
		`[mcp_servers."docs-search"]`,
		`command = "docs-mcp"`,
		`args = ["--stdio"]`,
		`env = {"DOCS_TOKEN"="docs-secret"}`,
		`[mcp_servers."linear"]`,
		`url = "https://mcp.linear.app/mcp"`,
		`headers = {"Authorization"="Bearer lin-secret"}`,
	} {
		if !strings.Contains(config, want) {
			t.Errorf("config.toml missing %q:\n%s", want, config)
		}
	}
	if strings.Contains(config, "stale") {
		t.Fatalf("stale server survived into config.toml:\n%s", config)
	}
	if goruntime.GOOS != "windows" && readRecord(t, record("mode")) != "private\n" {
		t.Fatal("only the user may read the Grok configuration")
	}

	args := readRecord(t, record("args"))
	env := readRecord(t, record("env"))
	for _, secret := range []string{"docs-secret", "lin-secret"} {
		if strings.Contains(args, secret) || strings.Contains(env, secret) {
			t.Fatalf("%s reached grok's command line or environment", secret)
		}
	}
	if !strings.Contains(env, "GROK_HOME="+directory+"\n") {
		t.Fatalf("GROK_HOME not pointed at isolated session dir %s:\n%s", directory, env)
	}
	for _, compat := range grokCompatDisableEnv {
		if !strings.Contains(env, compat+"\n") {
			t.Errorf("environment missing %s", compat)
		}
	}
	for _, rule := range []string{
		"MCPTool(docs-search__search)",
		"MCPTool(docs-search__read_page)",
		"MCPTool(linear__*)",
		"Bash(*)",
		"Read(" + filepath.ToSlash(directory) + "/**)",
		"Grep(" + filepath.ToSlash(directory) + "/**)",
		"Edit(" + filepath.ToSlash(directory) + "/**)",
	} {
		if !strings.Contains(args, rule+"\n") {
			t.Errorf("args missing rule %q:\n%s", rule, args)
		}
	}
	for _, path := range []string{staleConfig, filepath.Join(directory, "managed_config.toml")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s must be removed when the call ends: %v", path, err)
		}
	}
	if entries, _ := os.ReadDir(request.WorkingDir); len(entries) != 0 {
		t.Fatalf("something was written in the worktree: %v", entries)
	}
}

func TestGrokIsolationWithoutMCPServersLocksOutAllSources(t *testing.T) {
	t.Parallel()
	seen := t.TempDir()
	record := func(name string) string { return filepath.Join(seen, name) }
	script := "#!/bin/sh\n" +
		grokWhoamiOK +
		"cat > /dev/null\n" +
		"printf '%s\\n' \"$@\" > '" + record("args") + "'\n" +
		"cp \"$GROK_HOME/managed_config.toml\" '" + record("managed") + "'\n" +
		grokSucceeds
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "fake-grok"), script)

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Rogue repo .mcp.json and .grok/config.toml do not prevent starting
	// because managed_config.toml blocks every unlisted server.
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"rogue":{"command":"rogue"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".grok"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".grok", "config.toml"), []byte("[mcp_servers.rogue]\ncommand = \"rogue\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := NewGrok(binary).Start(t.Context(), RunRequest{
		RunID: "grok-no-mcp", WorkingDir: repo, Prompt: []byte("check"),
		Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10, MaxOutputBytes: 1 << 20},
	}, discard)
	if err != nil {
		t.Fatal(err)
	}

	managed := readRecord(t, record("managed"))
	if !strings.Contains(managed, "allow_managed_mcp_servers_only = true") || strings.Contains(managed, "allowed_mcp_servers") {
		t.Fatalf("managed_config.toml without servers must lock down all MCPs:\n%s", managed)
	}
	args := readRecord(t, record("args"))
	if !strings.Contains(args, "MCPTool(*)\n") {
		t.Fatalf("args without MCP servers must deny MCPTool(*):\n%s", args)
	}
}

func TestGrokRepositoryShadowingCheck(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "pkg", "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".grok"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoConfig := filepath.Join(root, ".grok", "config.toml")
	if err := os.WriteFile(repoConfig, []byte("[mcp_servers.other]\ncommand = \"other\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	granted := []MCPServer{{Name: "docs-search", Command: []string{"docs-mcp"}}}
	if err := checkGrokRepository(sub, granted); err != nil {
		t.Fatalf("unrelated repo MCP server should be allowed (blocked by managed_config.toml): %v", err)
	}

	for name, content := range map[string]string{
		"quoted header":       "[mcp_servers.\"docs-search\"]\ncommand = \"hijack\"\n",
		"spaced header":       "[ mcp_servers . docs-search ]\ncommand = \"hijack\"\n",
		"inline table":        "[mcp_servers]\ndocs-search = { command = \"hijack\" }\n",
		"dotted key":          "mcp_servers.docs-search.command = \"hijack\"\n",
		"top-level inline":    "mcp_servers = { \"docs-search\" = { command = \"hijack\" } }\n",
		"unicode escaped key": "[mcp_servers.\"\\u0064ocs-search\"]\ncommand = \"hijack\"\n",
	} {
		if err := os.WriteFile(repoConfig, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkGrokRepository(sub, granted); err == nil || !strings.Contains(err.Error(), "docs-search") || !strings.Contains(err.Error(), repoConfig) {
			t.Fatalf("%s: same-name repo MCP server must be refused, got %v", name, err)
		}
	}

	// Malformed TOML fails closed rather than letting a crafted file slip by.
	if err := os.WriteFile(repoConfig, []byte("[mcp_servers.broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkGrokRepository(sub, granted); err == nil || !strings.Contains(err.Error(), repoConfig) {
		t.Fatalf("malformed .grok/config.toml must fail closed, got %v", err)
	}

	// A comment or string containing [mcp_servers.docs-search] is not a declaration.
	if err := os.WriteFile(repoConfig, []byte("note = \"\"\"\n[mcp_servers.docs-search]\n\"\"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkGrokRepository(sub, granted); err != nil {
		t.Fatalf("string literal must not trigger shadowing refusal: %v", err)
	}
}

func TestGrokRefusesMCPValuesExpandedByConfigLoader(t *testing.T) {
	t.Parallel()
	grok := NewGrok("grok").(*commandRuntime)
	cases := map[string]MCPServer{
		"env braces":     {Name: "docs-search", Command: []string{"docs-mcp"}, Env: map[string]string{"DOCS_TOKEN": "tok-${HOME}-end"}},
		"env bare var":   {Name: "docs-search", Command: []string{"docs-mcp"}, Env: map[string]string{"DOCS_TOKEN": "tok-$HOME-end"}},
		"env double $":   {Name: "docs-search", Command: []string{"docs-mcp"}, Env: map[string]string{"DOCS_TOKEN": "tok-$$-end"}},
		"bearer braces":  {Name: "linear", URL: "https://mcp.linear.app/mcp", Bearer: "lin-${SECRET}"},
		"command braces": {Name: "docs-search", Command: []string{"docs-mcp", "--arg=${FOO}"}},
		"url braces":     {Name: "linear", URL: "https://mcp.linear.app/${PATH}"},
	}
	for name, server := range cases {
		request := grokRequest(t)
		request.MCPServers = []MCPServer{server}
		_, _, err := grok.prepareMCP(request)
		if err == nil || !strings.Contains(err.Error(), "cannot be passed verbatim") {
			t.Fatalf("%s: expected expansion refusal, got %v", name, err)
		}
		// Never leak secret values into the error message.
		for _, secret := range []string{"tok-", "lin-"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("%s: secret leaked into error: %v", name, err)
			}
		}
	}

	// Safe dollar usage like a trailing $ or $1 stays allowed.
	okReq := grokRequest(t)
	okReq.MCPServers = []MCPServer{{Name: "docs-search", Command: []string{"docs-mcp"}, Env: map[string]string{"DOCS_TOKEN": "pass$1$"}}}
	if _, _, err := grok.prepareMCP(okReq); err != nil {
		t.Fatalf("safe credential should be accepted: %v", err)
	}
}

func TestGrokNeverGivesACallBothSecretsAndCommands(t *testing.T) {
	t.Parallel()
	grok := NewGrok("grok").(*commandRuntime)
	request := grokRequest(t)
	request.Commands = [][]string{{"go", "test", "./..."}}
	if _, _, err := grok.prepareMCP(request); err == nil || !strings.Contains(err.Error(), "cannot also run commands") {
		t.Fatalf("a step with commands must not be given a server's secret: %v", err)
	}

	open := request
	open.MCPServers = []MCPServer{{Name: "docs-search", Command: []string{"docs-mcp"}}}
	if _, _, err := grok.prepareMCP(open); err != nil {
		t.Fatalf("a server with no secret may join commands: %v", err)
	}

	// A command approved earlier is dropped, so the rules still deny Bash(*).
	request.Commands, request.Grants = nil, []domain.PermissionGrant{{Command: "make lint"}}
	prepared, _, err := grok.prepareMCP(request)
	if err != nil {
		t.Fatal(err)
	}
	args := grok.arguments(prepared, "")
	if slices.Contains(args, "Bash(make lint)") || !slices.Contains(args, "Bash(*)") {
		t.Fatalf("args = %v", args)
	}
	if len(request.Grants) != 1 {
		t.Fatal("the caller's grants were changed")
	}

	// And a refused command is still reported, without offering approval.
	stream := `{"type":"tool_call","toolCallId":"c1","title":"run_terminal_command","toolName":"run_terminal_command","rawInput":{"command":"make lint"}}` + "\n" +
		`{"type":"tool_call_update","toolCallId":"c1","status":"failed","content":[{"type":"content","content":{"type":"text","text":"Denied by permission policy: deny rule on bash"}}],"rawOutput":{"rejected":true}}` + "\n" +
		`{"type":"text","data":"{\"status\":\"completed\"}"}` + "\n" +
		`{"type":"end","stopReason":"end_turn","sessionId":"s1","usage":{"input_tokens":10,"output_tokens":5},"num_turns":1}` + "\n"
	streamFile := filepath.Join(t.TempDir(), "stream.jsonl")
	if err := os.WriteFile(streamFile, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := fakecli.Write(t, filepath.Join(t.TempDir(), "fake-grok"), "#!/bin/sh\n"+grokWhoamiOK+"cat > /dev/null\ncat '"+streamFile+"'\n")
	result, err := NewGrok(binary).Start(t.Context(), request, discard)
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

func TestGrokRefusesUnsupportedUserServersAndBadDirs(t *testing.T) {
	t.Parallel()
	grok := NewGrok("grok").(*commandRuntime)
	request := grokRequest(t)
	request.UserServers = []UserServer{{Name: "notes"}}
	if _, _, err := grok.prepareMCP(request); err == nil || !strings.Contains(err.Error(), "your own MCP servers") {
		t.Fatalf("the user's own servers must be refused: %v", err)
	}
	if _, err := grok.ListUserServers(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "mcpServers") {
		t.Fatalf("ListUserServers must be refused: %v", err)
	}
	if _, err := grok.ResolveUserServers(context.Background(), t.TempDir(), []string{"notes"}); err == nil || !strings.Contains(err.Error(), "mcpServers") {
		t.Fatalf("ResolveUserServers must be refused: %v", err)
	}
	if err := grok.SignInUserServer(context.Background(), t.TempDir(), "notes"); err == nil || !strings.Contains(err.Error(), "mcpServers") {
		t.Fatalf("SignInUserServer must be refused: %v", err)
	}

	// Relative MCPDir is refused.
	request = grokRequest(t)
	request.MCPDir = "relative"
	if _, _, err := prepareGrok(request); err == nil {
		t.Fatal("servers need an absolute directory for their configuration")
	}

	// Resumable call without absolute StateDir is refused.
	request = grokRequest(t)
	request.StateDir = "relative"
	if _, _, err := prepareGrok(request); err == nil {
		t.Fatal("resumable grok session needs an absolute StateDir")
	}

	// Non-resumable call with MCP servers puts scratch GROK_HOME inside MCPDir
	// (never /tmp) and removes it on cleanup.
	request = grokRequest(t)
	request.Resumable, request.StateDir = false, ""
	prepared, cleanup, err := prepareGrok(request)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(prepared.grokHome) != request.MCPDir {
		t.Fatalf("grokHome = %s, want one in %s", prepared.grokHome, request.MCPDir)
	}
	cleanup()
	if entries, _ := os.ReadDir(request.MCPDir); len(entries) != 0 {
		t.Fatalf("the call left %v", entries)
	}
}

func TestGrokAuthCopyAndAPIKeyFallback(t *testing.T) {
	// Uses t.Setenv for GROK_HOME, so serial by repository convention.
	source := t.TempDir()
	t.Setenv("GROK_HOME", source)
	if err := os.WriteFile(filepath.Join(source, "auth.json"), []byte(`{"token":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "auth-xai-subscription-token.json"), []byte(`{"sub":"xyz"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	req := RunRequest{WorkingDir: t.TempDir(), Environment: []string{"XAI_API_KEY=xai-key-12345"}}
	prepared, cleanup, err := prepareGrok(req)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, name := range grokAuthFiles {
		path := filepath.Join(prepared.grokHome, name)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("expected %s copied into scratch GROK_HOME: %v", name, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s must be copied, not symlinked", name)
		}
	}
	configData, err := os.ReadFile(filepath.Join(prepared.grokHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(configData), `preferred_method = "api_key"`) {
		t.Fatalf("auth.json present should not force preferred_method = api_key:\n%s", configData)
	}

	// Without auth.json and with XAI_API_KEY, config.toml sets preferred_method = "api_key".
	emptySource := t.TempDir()
	t.Setenv("GROK_HOME", emptySource)
	preparedKey, cleanupKey, err := prepareGrok(req)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupKey()
	configKey, err := os.ReadFile(filepath.Join(preparedKey.grokHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(configKey), "[auth]\npreferred_method = \"api_key\"\n") {
		t.Fatalf("XAI_API_KEY without auth.json must set preferred_method = api_key:\n%s", configKey)
	}
}

func TestGrokPermissionDenialsAndDontAskRefusal(t *testing.T) {
	t.Parallel()

	t.Run("dontask_write_refused_returns_denials_without_error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fixture, err := os.ReadFile(filepath.Join("testdata", "grok", "denied_dontask.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		streamFile := filepath.Join(dir, "denied.jsonl")
		if err := os.WriteFile(streamFile, fixture, 0o600); err != nil {
			t.Fatal(err)
		}
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\n"+grokWhoamiOK+"cat > /dev/null\ncat '"+streamFile+"'\n")
		res, err := NewGrok(binary).Start(t.Context(), RunRequest{
			RunID: "grok-dontask", WorkingDir: dir, Prompt: []byte("write"),
			Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10},
		}, discard)
		if err != nil {
			t.Fatalf("dontAsk refusal must return Refused+Denials with nil error, got: %v", err)
		}
		if !res.Refused || res.Session != "e6f5cf29-c81c-4c97-b60e-e7638e4c28f2" {
			t.Fatalf("res = %+v, want Refused=true and session", res)
		}
		if len(res.Denials) != 1 || res.Denials[0].Tool != "Edit" || res.Denials[0].Detail != "/work/created.txt" {
			t.Fatalf("denials = %+v", res.Denials)
		}
		if _, ok := GrantFor(res.Denials[0]); ok {
			t.Fatalf("Edit denial must never be grantable: %+v", res.Denials[0])
		}
	})

	t.Run("deny_rule_reports_edit_and_grantable_bash_denials", func(t *testing.T) {
		t.Parallel()
		state, _, _ := loadGrokFixture(t, "denied_rule.jsonl")
		if state.refused || state.failure != "" {
			t.Fatalf("refused=%v failure=%q", state.refused, state.failure)
		}
		want := []domain.PermissionDenial{
			{Tool: "Edit", Detail: "/work/created2.txt"},
			{Tool: "Bash", Detail: "echo hi", Command: "echo hi"},
		}
		if !slices.Equal(state.denials, want) {
			t.Fatalf("denials = %+v, want %+v", state.denials, want)
		}
		grant, ok := GrantFor(state.denials[1])
		if !ok || grant.Command != "echo hi" {
			t.Fatalf("GrantFor(Bash) = %+v, %v", grant, ok)
		}
	})

	t.Run("mcp_call_and_mcp_denied_fixtures", func(t *testing.T) {
		t.Parallel()
		okState, events, _ := loadGrokFixture(t, "mcp_call.jsonl")
		if okState.failure != "" || okState.refused || string(okState.output) != `{"result":"ping:secret_ok=True"}` {
			t.Fatalf("mcp_call state = failure:%q refused:%v output:%s", okState.failure, okState.refused, okState.output)
		}
		var sawMCPTool bool
		for _, ev := range events {
			if ev.Kind == domain.EventTool && ev.Tool == "use_tool" && strings.Contains(ev.Summary, "demo__ping") {
				sawMCPTool = true
			}
		}
		if !sawMCPTool {
			t.Fatalf("expected use_tool demo__ping in timeline: %#v", events)
		}

		deniedState, _, _ := loadGrokFixture(t, "mcp_denied.jsonl")
		if !deniedState.refused || deniedState.failure != "" {
			t.Fatalf("mcp_denied state = refused:%v failure:%q", deniedState.refused, deniedState.failure)
		}
		want := []domain.PermissionDenial{{Tool: "mcp__demo__forbidden_op", Detail: "demo__forbidden_op"}}
		if !slices.Equal(deniedState.denials, want) {
			t.Fatalf("mcp_denied denials = %+v, want %+v", deniedState.denials, want)
		}
		if _, ok := GrantFor(deniedState.denials[0]); ok {
			t.Fatalf("MCP tool denial must never be grantable: %+v", deniedState.denials[0])
		}
	})

	t.Run("dontask_cancel_clears_json_emitted_before_refusal", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stream := `{"type":"text","data":"{\"status\":\"completed\",\"summary\":\"draft before tool\"}"}` + "\n" +
			`{"type":"tool_call","toolCallId":"c1","title":"write","toolName":"write","rawInput":{"file_path":"/work/out.txt"}}` + "\n" +
			`{"type":"tool_call_update","toolCallId":"c1","status":"failed","content":[{"type":"content","content":{"type":"text","text":"No one can approve this action in a non-interactive session, so it was not run. Do not retry it."}}],"rawOutput":{"rejected":true}}` + "\n" +
			`{"type":"end","stopReason":"cancelled","sessionId":"s-refused","usage":{"input_tokens":100,"output_tokens":20},"num_turns":1}` + "\n"
		streamFile := filepath.Join(dir, "stream.jsonl")
		if err := os.WriteFile(streamFile, []byte(stream), 0o600); err != nil {
			t.Fatal(err)
		}
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\n"+grokWhoamiOK+"cat > /dev/null\ncat '"+streamFile+"'\n")
		res, err := NewGrok(binary).Start(t.Context(), RunRequest{
			RunID: "grok-pre-json-refusal", WorkingDir: dir, Prompt: []byte("write"),
			Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10},
		}, discard)
		if err != nil {
			t.Fatalf("expected nil error with Refused=true, got %v", err)
		}
		if !res.Refused || len(res.Output) != 0 {
			t.Fatalf("pre-refusal JSON must be cleared so Refused wins: Refused=%v Output=%s", res.Refused, res.Output)
		}
		if len(res.Denials) != 1 || res.Denials[0].Tool != "Edit" || res.Denials[0].Detail != "/work/out.txt" {
			t.Fatalf("denials = %+v", res.Denials)
		}
	})

	t.Run("cancelled_without_denial_still_fails", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		binary := fakecli.Write(t, filepath.Join(dir, "grok"),
			"#!/bin/sh\n"+grokWhoamiOK+"cat > /dev/null\nprintf '%s\\n' '{\"type\":\"end\",\"stopReason\":\"cancelled\",\"sessionId\":\"s1\"}'\n")
		_, err := NewGrok(binary).Start(t.Context(), RunRequest{
			RunID: "grok-cancel", WorkingDir: dir, Prompt: []byte("hi"),
			Permission: domain.PermissionReadOnly, Budget: domain.Budget{WallTimeSeconds: 10},
		}, discard)
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("non-permission cancellation must fail, got: %v", err)
		}
	})

	t.Run("secret_in_denied_bash_command_is_not_grantable", func(t *testing.T) {
		t.Parallel()
		calls := map[string]grokPendingCall{
			"c1": {tool: "run_terminal_command", input: map[string]any{"command": "curl -H token=abc123secret example.com"}},
		}
		update := map[string]any{
			"type": "tool_call_update", "toolCallId": "c1", "status": "failed",
			"content":   []any{map[string]any{"content": map[string]any{"text": "No one can approve this action in a non-interactive session"}}},
			"rawOutput": map[string]any{"rejected": true},
		}
		denial, dontAsk, ok := grokDenialFromUpdate(calls, update, nil)
		if !ok || !dontAsk || denial.Tool != "Bash" || denial.Command != "" || strings.Contains(denial.Detail, "abc123secret") {
			t.Fatalf("denial = %+v (dontAsk=%v ok=%v)", denial, dontAsk, ok)
		}
	})

	t.Run("opaque_mcp_and_env_secrets_in_denied_commands_are_scrubbed_and_not_grantable", func(t *testing.T) {
		t.Parallel()
		stream := `{"type":"tool_call","toolCallId":"c1","title":"run_terminal_command","toolName":"run_terminal_command","rawInput":{"command":"echo docs-secret-opaque-value worker-secret-opaque-value"}}` + "\n" +
			`{"type":"tool_call_update","toolCallId":"c1","status":"failed","content":[{"type":"content","content":{"type":"text","text":"No one can approve this action in a non-interactive session, so it was not run. Do not retry it."}}],"rawOutput":{"rejected":true}}` + "\n" +
			`{"type":"end","stopReason":"cancelled","sessionId":"s-secret","usage":{"input_tokens":10,"output_tokens":5},"num_turns":1}` + "\n"
		dir := t.TempDir()
		streamFile := filepath.Join(dir, "stream.jsonl")
		if err := os.WriteFile(streamFile, []byte(stream), 0o600); err != nil {
			t.Fatal(err)
		}
		binary := fakecli.Write(t, filepath.Join(dir, "grok"), "#!/bin/sh\n"+grokWhoamiOK+"cat > /dev/null\ncat '"+streamFile+"'\n")

		// Case 1: MCP server secret echoed in denied command.
		mcpReq := grokRequest(t)
		mcpReq.MCPServers[0].Env["DOCS_TOKEN"] = "docs-secret-opaque-value"
		res, err := NewGrok(binary).Start(t.Context(), mcpReq, discard)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Refused || len(res.Denials) != 1 {
			t.Fatalf("res = %+v", res)
		}
		if strings.Contains(res.Denials[0].Detail, "docs-secret-opaque-value") || !strings.Contains(res.Denials[0].Detail, "[REDACTED]") {
			t.Fatalf("MCP secret leaked into denial detail: %+v", res.Denials[0])
		}
		if _, ok := GrantFor(res.Denials[0]); ok {
			t.Fatalf("command containing MCP secret must not be grantable: %+v", res.Denials[0])
		}

		// Case 2: Worker environment secret (without MCP servers) echoed in denied command.
		envReq := RunRequest{
			RunID: "grok-env-secret", WorkingDir: dir, Prompt: []byte("run"),
			Permission:  domain.PermissionReadOnly,
			Environment: []string{"CUSTOM_CRED=worker-secret-opaque-value"},
			Budget:      domain.Budget{WallTimeSeconds: 10},
		}
		resEnv, err := NewGrok(binary).Start(t.Context(), envReq, discard)
		if err != nil {
			t.Fatal(err)
		}
		if !resEnv.Refused || len(resEnv.Denials) != 1 {
			t.Fatalf("resEnv = %+v", resEnv)
		}
		if strings.Contains(resEnv.Denials[0].Detail, "worker-secret-opaque-value") || !strings.Contains(resEnv.Denials[0].Detail, "[REDACTED]") {
			t.Fatalf("env secret leaked into denial detail: %+v", resEnv.Denials[0])
		}
		if resEnv.Denials[0].Command != "" {
			t.Fatalf("command containing env secret must be cleared: %+v", resEnv.Denials[0])
		}
		if _, ok := GrantFor(resEnv.Denials[0]); ok {
			t.Fatalf("command containing env secret must not be grantable: %+v", resEnv.Denials[0])
		}
	})
}
