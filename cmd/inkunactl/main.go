package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/artifact"
	"github.com/inkuna-ai/inkuna/internal/engine"
	"github.com/inkuna-ai/inkuna/internal/prereq"
	"github.com/inkuna-ai/inkuna/internal/proc"
	"github.com/inkuna-ai/inkuna/internal/secrets"
	"github.com/inkuna-ai/inkuna/internal/skill"
)

func main() {
	runNatively()
	if err := runIO(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		code := 1
		var failure exitError
		if errors.As(err, &failure) {
			code = failure.code
		}
		if message := err.Error(); message != "" {
			_, _ = fmt.Fprintln(os.Stderr, "inkunactl:", message)
		}
		os.Exit(code)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	return runIO(args, stdin, stdout, io.Discard)
}

func runIO(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" {
		_, err := fmt.Fprintln(stdout, strings.Join([]string{
			"inkunactl install [--check] [--yes]  check what Inkuna needs, then build Inkuna and put the app and CLI in place",
			"                                     --check only reports what is needed; --yes agrees to the install's own steps",
			"inkunactl update [--check | --rollback] [--channel stable|edge] [--yes]",
			"                                     fetch the install's checkout, move it to the newest release (or origin/main on edge), build, and swap the build in",
			"                                     --check only says what changed; --rollback swaps the previous build back; --channel switches and is remembered",
			"inkunactl setup                      interactive wizard: writes inkuna.yaml, stores secrets in the keychain",
			"inkunactl init [REPOSITORY]          add .inkuna/out/ to the repository's .gitignore",
			"inkunactl config [show|example]      print the effective configuration or a starter inkuna.yaml",
			"inkunactl secret set NAME            store a secret (value read from stdin)",
			"inkunactl secret delete NAME | list  manage keychain entries",
			"inkunactl agents list REPOSITORY     list built-in, global, and repository agents",
			"inkunactl agent validate FILE        validate one agent definition",
			"inkunactl rules show [--expanded] REPOSITORY",
			"                                     print the effective rules document; --expanded resolves shared stages",
			"inkunactl rules validate FILE        validate a rules file",
			"inkunactl stages list [REPOSITORY]   list built-in, global, and repository shared stages and groups",
			"inkunactl catalog list [REPOSITORY] | catalog show NAME [--source SOURCE] [REPOSITORY]",
			"                                     list the agents, skills, rules, shared stages, and groups ready to add, or print one",
			"inkunactl catalog add NAME [--global] [--source SOURCE] [REPOSITORY]",
			"                                     copy an item, and what it needs, into .inkuna/ or the global directories",
			"inkunactl catalog sources [REPOSITORY]",
			"                                     what the definition sources shared when the app last asked them",
			"inkunactl docs list REPOSITORY       print the doc index: paths, frontmatter, and problems",
			"inkunactl docs validate [--changed-since REF] REPOSITORY",
			"                                     print doc problems; exit 1 if any, 2 if the check cannot run",
			"inkunactl doctor                     check local dependencies and authentication",
			"inkunactl version [--json]           print the version and commit this build was made from",
			"inkunactl skill validate DIR | skill run DIR ACTION | skills export ROOT TARGET REPOSITORY",
			"inkunactl artifact put STORE NAME MEDIA_TYPE | artifact read STORE DIGEST",
			"inkunactl workflow validate [--json] [--non-interactive] FILE",
			"inkunactl workflow plan [--json] [--project ID|PATH] OBJECTIVE | --from RUN_ID",
			"                                     plan a task, or a rerun of a stopped run, without starting it",
			"inkunactl workflow approve --plan PLAN_ID --digest SHA256 | --run RUN_ID --decision ID --stage STAGE --round N (--approve | --request-changes TEXT)",
			"                                     approve a plan version, or answer a run's review gate and follow the run",
			"inkunactl workflow run [--json | --jsonl] (--approval ID | --plan PLAN_ID --digest SHA256 | OBJECTIVE) [--non-interactive] [--no-wait] [--answers FILE]",
			"                                     start a run and follow it until it ends or pauses at a review gate; Ctrl-C or --timeout cancels it",
			"inkunactl workflow run --dry-run [--json] [--project ID|PATH] OBJECTIVE",
			"                                     plan a task and print the plan, saving and starting nothing; its model calls are paid for",
			"inkunactl workflow resume --round N RUN_ID | workflow cancel RUN_ID",
			"                                     resume a stopped run where it stopped, or cancel one",
			"inkunactl workflow status [--json] [RUN_ID] | workflow decisions [--json] [--run RUN_ID]",
			"                                     print a run, a page of runs, or what runs wait on; read-only, beside the app",
			"inkunactl workflow events [--json | --jsonl] [--after CURSOR] [--follow [--timeout DURATION]] RUN_ID",
			"                                     print a run's events; --follow waits for each until the run ends",
			"inkunactl usage [--sections] RUN_ID  print each model call of a run: tokens, cost, and prompt bytes",
			"inkunactl run events [--after N] RUN_ID",
			"                                     print a run's events as JSON lines: facts only, never what a worker wrote",
			"inkunactl run manifest [--patch FILE] RUN_ID",
			"                                     print a run's configuration, time, usage, and patch as one JSON document; --patch also writes the patch",
			"inkunactl usage export [--since DATE] [--format csv|jsonl]",
			"                                     write every model call with its cost, as the usage sinks receive it",
			"inkunactl sinks [--json] | sinks dead [--json] [--limit N] NAME",
			"                                     where each sink stands and what it set aside; read-only, beside the app",
			"inkunactl sinks redeliver [--json] NAME (--all | ID...) | sinks forget [--json] NAME",
			"                                     offer dead letters again at the next start, or forget a sink the build dropped",
			"inkunactl diff [--commit SHA | --step ID] [--out FILE] [--open] [--split] [--include-large] RUN_ID",
			"                                     write a run's changes, commits, and checks as one HTML page",
			"inkunactl cost [--since DATE] [--csv] | cost TASK [--by step|agent|runtime|model] [--csv]",
			"                                     print what each task cost, or one task's breakdown",
			"inkunactl tasks list [--finished]    list tasks with their runs; --finished lists those a delete accepts",
			"inkunactl tasks delete [--remove-worktrees] [--delete-branches] TASK...",
			"                                     delete finished tasks and their history, after asking",
			"inkunactl branch new --type TYPE [--story ID] [--base BRANCH] [--push] DESCRIPTION...",
			"inkunactl branch init [--write] [--no-orchestrator] [REPOSITORY] | branch show [REPOSITORY]",
		}, "\n"))
		return err
	}
	keychain := secrets.Keyring{}
	switch args[0] {
	case "install":
		return runInstall(args[1:], stdin, stdout)
	case "update":
		return runUpdate(args[1:], stdin, stdout)
	case "setup":
		return runSetup(stdin, stdout, keychain, prereq.System{})
	case "init":
		return runInit(args[1:], stdout)
	case "config":
		if len(args) > 1 && args[1] == "example" {
			return renderExampleConfig(stdout)
		}
		return runConfig(stdout, keychain)
	case "secret":
		return runSecret(args[1:], stdin, stdout, keychain)
	case "agents":
		return runAgents(args[1:], stdout)
	case "agent":
		if len(args) != 3 || args[1] != "validate" {
			return errors.New("usage: agent validate FILE")
		}
		return runAgentValidate(args[2], stdout)
	case "rules":
		return runRules(args[1:], stdout)
	case "stages":
		return runStages(args[1:], stdout)
	case "catalog":
		return runCatalog(args[1:], stdout)
	case "docs":
		return runDocs(args[1:], stdout)
	case "branch":
		return runBranch(args[1:], stdout)
	case "run":
		return runRun(args[1:], stdout)
	case "usage":
		return runUsage(args[1:], stdout)
	case "sinks":
		return runSinks(args[1:], stdin, stdout, stderr, lazyWorkflowRedactor(keychain))
	case "diff":
		return runDiff(args[1:], stdout)
	case "cost":
		return runCost(args[1:], stdout)
	case "tasks":
		return runTasks(args[1:], stdin, stdout)
	case "doctor":
		return runDoctor(stdout)
	case "version":
		return runVersion(args[1:], stdout)
	case "skill":
		if len(args) < 3 {
			return errors.New("skill requires validate DIR or run DIR ACTION")
		}
		pkg, err := skill.Load(args[2])
		if err != nil {
			return err
		}
		if args[1] == "validate" {
			return writeJSON(stdout, pkg)
		}
		if args[1] != "run" || len(args) != 4 {
			return errors.New("usage: skill run DIR ACTION")
		}
		return runSkill(pkg, args[3], stdin, stdout)
	case "skills":
		if len(args) != 5 || args[1] != "export" {
			return errors.New("usage: skills export ROOT TARGET REPOSITORY")
		}
		packages, err := skill.Discover(args[2])
		if err != nil {
			return err
		}
		return skill.Export(packages, args[4], args[3])
	case "artifact":
		if len(args) < 4 {
			return errors.New("artifact requires put or read")
		}
		store, err := artifact.New(args[2])
		if err != nil {
			return err
		}
		if args[1] == "put" && len(args) == 5 {
			ref, err := store.Put(args[3], args[4], stdin)
			if err != nil {
				return err
			}
			return writeJSON(stdout, ref)
		}
		if args[1] == "read" && len(args) == 4 {
			reader, err := store.Open(args[3])
			if err != nil {
				return err
			}
			defer func() { _ = reader.Close() }()
			_, err = io.Copy(stdout, reader)
			return err
		}
		return errors.New("usage: artifact put STORE NAME MEDIA_TYPE | artifact read STORE DIGEST")
	case "workflow":
		return runWorkflow(args[1:], stdin, stdout, stderr, lazyWorkflowRedactor(keychain))
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runSkill(pkg skill.Package, name string, stdin io.Reader, stdout io.Writer) error {
	action, ok := pkg.Manifest.Actions[name]
	if !ok {
		return fmt.Errorf("unknown skill action %q", name)
	}
	input, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(action.Timeout)*time.Second)
	defer cancel()
	script := filepath.Join(pkg.Directory, filepath.Clean(action.Script))
	command := proc.Command(ctx, action.Interpreter, script)
	command.Dir = pkg.Directory
	command.Stdin = bytes.NewReader(input)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err = command.Run()
	storeRoot := filepath.Join(pkg.Directory, ".artifacts")
	store, storeErr := artifact.New(storeRoot)
	if storeErr != nil {
		return storeErr
	}
	ref, storeErr := store.Put(name+".log", "text/plain", bytes.NewReader(output.Bytes()))
	if storeErr != nil {
		return storeErr
	}
	result := map[string]any{"ok": err == nil, "artifact": ref, "summary": strings.TrimSpace(limit(output.String(), 1024))}
	if ctx.Err() != nil {
		result["error"] = ctx.Err().Error()
	} else if err != nil {
		result["error"] = err.Error()
	}
	if writeErr := writeJSON(stdout, result); writeErr != nil {
		return writeErr
	}
	return err
}

func limit(value string, size int) string {
	if len(value) <= size {
		return value
	}
	return value[:size] + "…"
}
func execGit(ctx context.Context, directory string, args ...string) *proc.Cmd {
	command := proc.Command(ctx, "git", args...)
	command.Dir = directory
	return command
}

func writeJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// runDoctor reports what the desktop's setup screen checks, from an engine
// on a throwaway data directory. A failed start is reported by the checks
// rather than returned, as the setup screen shows it: the doctor is what a
// person runs when something is wrong.
func runDoctor(stdout io.Writer) error {
	ctx := context.Background()
	doctor, err := engine.New(engine.Options{DataDir: filepath.Join(os.TempDir(), "inkuna-doctor")})
	if err != nil {
		return err
	}
	defer func() { _ = doctor.Close(ctx) }()
	_ = doctor.Start(ctx)
	return writeJSON(stdout, app.Doctor(doctor.Service()))
}
