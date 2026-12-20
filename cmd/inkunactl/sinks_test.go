package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	inkuna "github.com/inkuna-ai/inkuna/internal/app"
	"github.com/inkuna-ai/inkuna/internal/storage"
)

// sinksFixture is a data directory whose last start registered
// example/audit, after an earlier one also had example/old, with three audit
// events queued. The first was set aside for example/audit, refused with an
// error that quotes a declared secret where a table column cuts it, and the
// second for example/old.
func sinksFixture(t *testing.T) (dataDir, installation string) {
	t.Helper()
	dataDir = t.TempDir()
	t.Setenv("INKUNA_DATA_DIR", dataDir)
	t.Setenv("INKUNA_CONFIG", filepath.Join(dataDir, "inkuna.yaml"))
	store, err := storage.Open(filepath.Join(dataDir, "inkuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ctx := context.Background()
	store.EnableOutbox(nil, storage.OutboxAudit)
	if _, err := store.RegisterOutboxSinks(ctx, []storage.SinkRegistration{{Name: "example/audit", Kind: storage.OutboxAudit, Kinds: []string{"approval"}}, {Name: "example/old", Kind: storage.OutboxAudit}}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := store.QueueAudit(ctx, storage.AuditRecord{Kind: "approval"}); err != nil {
			t.Fatal(err)
		}
	}
	records, err := store.Outbox(ctx, storage.OutboxAudit, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetAside(ctx, "example/audit", records[0].ID, storage.DeadPermanent, "rejected by the archive after a long wait, with the key supersecret999", 1, true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAside(ctx, "example/old", records[1].ID, storage.DeadRefused, "offline", 40, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RegisterOutboxSinks(ctx, []storage.SinkRegistration{{Name: "example/audit", Kind: storage.OutboxAudit, Kinds: []string{"approval"}}}); err != nil {
		t.Fatal(err)
	}
	if installation, err = store.Installation(ctx); err != nil {
		t.Fatal(err)
	}
	return dataDir, installation
}

// sinks runs inkunactl sinks with a declared secret and returns its stdout,
// its stderr, and its exit code.
func sinks(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runSinks(args, nil, &stdout, &stderr, staticRedactor(namedSecret{name: "ARCHIVE_KEY", value: "supersecret999"}))
	code := 0
	if err != nil {
		var failure exitError
		if !errors.As(err, &failure) {
			t.Fatalf("sinks %v returned %v, not an exit code", args, err)
		}
		code = failure.code
	}
	return stdout.String(), stderr.String(), code
}

// envelope decodes a --json result, with its result into result.
func envelope(t *testing.T, output string, result any) workflowResult {
	t.Helper()
	var raw struct {
		workflowResult
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(output), &raw); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if result != nil && len(raw.Result) > 0 {
		if err := json.Unmarshal(raw.Result, result); err != nil {
			t.Fatal(err)
		}
	}
	return raw.workflowResult
}

func TestSinksListWhereEachStandsWithItsSecretsRedacted(t *testing.T) {
	_, installation := sinksFixture(t)
	output, _, code := sinks(t, "--json")
	var listed sinksResult
	result := envelope(t, output, &listed)
	if code != exitOK || result.Status != statusOK || result.Command != "sinks" || listed.Installation != installation || len(listed.Sinks) != 2 {
		t.Fatalf("sinks --json = %s (exit %d)", output, code)
	}
	audit, old := listed.Sinks[0], listed.Sinks[1]
	if audit.Name != "example/audit" || !audit.Registered || audit.DeadLetters != 1 || audit.Backlog != 2 || audit.Newest == nil ||
		audit.Newest.ID != installation+"/audit/1" || audit.Newest.Reason != storage.DeadPermanent || strings.Join(audit.Kinds, ",") != "approval" {
		t.Fatalf("example/audit = %+v (newest %+v)", audit, audit.Newest)
	}
	if old.Name != "example/old" || old.Registered || old.DeadLetters != 1 {
		t.Fatalf("example/old = %+v", old)
	}
	if strings.Contains(output, "supersecret999") || !strings.Contains(output, "[REDACTED]") {
		t.Fatalf("a declared secret in a sink's error was not redacted: %s", output)
	}

	human, _, code := sinks(t)
	if code != exitOK || !strings.Contains(human, "example/audit  audit (approval)") || !strings.Contains(human, "example/old    audit             missing") {
		t.Fatalf("sinks =\n%s", human)
	}
	dead, _, code := sinks(t, "dead", "example/audit")
	// The column cuts the error at 60 runes, inside the secret: the part
	// before the cut must not show.
	if code != exitOK || !strings.Contains(dead, installation+"/audit/1  permanent") || strings.Contains(dead, "key sup") {
		t.Fatalf("sinks dead =\n%s", dead)
	}
	if output, _, code := sinks(t, "dead", "--json", "example/nothing"); code != exitInvalid || envelope(t, output, nil).Error.Code != "not_found" {
		t.Fatalf("a sink the data directory never had: %s (exit %d)", output, code)
	}
}

func TestSinksRedeliverQueuesOnlyDeadLettersByTheirIDs(t *testing.T) {
	dataDir, installation := sinksFixture(t)
	// Not a dead letter of the sink: nothing is queued.
	if output, _, code := sinks(t, "redeliver", "--json", "example/audit", installation+"/audit/1", installation+"/audit/2"); code != exitInvalid || envelope(t, output, nil).Error.Code != "invalid" {
		t.Fatalf("redelivering a record that is not a dead letter: %s (exit %d)", output, code)
	}
	if _, stderr, code := sinks(t, "redeliver", "example/audit"); code != exitInvalid || !strings.Contains(stderr, "--all or the IDs") {
		t.Fatalf("redeliver without --all or IDs: %s (exit %d)", stderr, code)
	}
	// Named twice, it is one dead letter, queued and counted once.
	output, _, code := sinks(t, "redeliver", "--json", "example/audit", installation+"/audit/1", installation+"/audit/1")
	var change sinkChange
	if envelope(t, output, &change); code != exitOK || change.Queued != 1 {
		t.Fatalf("redeliver = %s (exit %d)", output, code)
	}
	var listed deadLettersResult
	output, _, _ = sinks(t, "dead", "--json", "example/audit")
	if envelope(t, output, &listed); len(listed.DeadLetters) != 1 || !listed.DeadLetters[0].Redeliver {
		t.Fatalf("after redeliver the dead letters are %s", output)
	}
	if output, _, code := sinks(t, "redeliver", "--json", "example/old", "--all"); code != exitOK || envelope(t, output, &change).Status != statusOK || change.Queued != 1 {
		t.Fatalf("redeliver --all = %s (exit %d)", output, code)
	}

	// While the app holds the data directory, nothing is changed, but the
	// list still reads.
	unlock, err := inkuna.LockDataDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if output, _, code := sinks(t, "redeliver", "--json", "example/audit", "--all"); code != exitFailed || envelope(t, output, nil).Error.Code != "data_dir_in_use" {
		t.Fatalf("redeliver beside the app: %s (exit %d)", output, code)
	}
	if _, _, code := sinks(t); code != exitOK {
		t.Fatalf("listing beside the app exited %d", code)
	}
}

func TestSinksForgetOnlyASinkTheBuildDropped(t *testing.T) {
	sinksFixture(t)
	if output, _, code := sinks(t, "forget", "--json", "example/audit"); code != exitInvalid || !strings.Contains(envelope(t, output, nil).Error.Message, "remove it from the build first") {
		t.Fatalf("forgetting a registered sink: %s (exit %d)", output, code)
	}
	output, _, code := sinks(t, "forget", "--json", "example/old")
	var change sinkChange
	if envelope(t, output, &change); code != exitOK || !change.Forgotten {
		t.Fatalf("forget = %s (exit %d)", output, code)
	}
	var listed sinksResult
	output, _, _ = sinks(t, "--json")
	if envelope(t, output, &listed); len(listed.Sinks) != 1 || listed.Sinks[0].Name != "example/audit" {
		t.Fatalf("after forgetting, sinks = %s", output)
	}
	if output, _, code := sinks(t, "forget", "--json", "example/old"); code != exitInvalid || envelope(t, output, nil).Error.Code != "not_found" {
		t.Fatalf("forgetting it again: %s (exit %d)", output, code)
	}
}
