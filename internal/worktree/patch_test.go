package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// patchFixture is a repository with a base commit and a head commit whose
// changes git can write in more than one way: a rename, a binary file, a
// new file with an odd name and no newline at its end, a deletion, and a
// change inside a function.
func patchFixture(t *testing.T) (repository, base, head string) {
	t.Helper()
	repository = t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repository, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, repository, "init", "-q")
	for key, value := range map[string]string{"user.email": "inkuna@example.invalid", "user.name": "Inkuna Test", "commit.gpgsign": "false", "core.autocrlf": "false"} {
		runGit(t, repository, "config", key, value)
	}
	body := strings.Repeat("a line that stays\n", 12)
	write("main.go", "package main\n\nfunc main() {\n"+strings.Repeat("\tprintln(1)\n", 9)+"}\n")
	write("moved.txt", body)
	write("gone.txt", "gone\n")
	write("image.bin", "\x00\x01\x02 before")
	runGit(t, repository, "add", "-A")
	runGit(t, repository, "commit", "-qm", "base")
	base = strings.TrimSpace(gitOutput(t, repository, "rev-parse", "HEAD"))
	write("main.go", "package main\n\nfunc main() {\n"+strings.Repeat("\tprintln(1)\n", 8)+"\tprintln(2)\n}\n")
	runGit(t, repository, "mv", "moved.txt", "renamed.txt")
	runGit(t, repository, "rm", "-q", "gone.txt")
	write("image.bin", "\x00\x01\x02 after")
	write("naïve name.txt", "no newline at the end")
	runGit(t, repository, "add", "-A")
	runGit(t, repository, "commit", "-qm", "head")
	return repository, base, strings.TrimSpace(gitOutput(t, repository, "rev-parse", "HEAD"))
}

func TestAPatchGivesTheTreeItNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repository, base, head := patchFixture(t)
	digest, err := DigestPatch(ctx, repository, base, head)
	if err != nil {
		t.Fatal(err)
	}
	var patch bytes.Buffer
	if err := WritePatch(ctx, repository, base, head, &patch); err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(patch.Bytes()); digest.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("the hash is %s, and the patch written hashes to %x", digest.SHA256, sum)
	}
	if strings.Contains(patch.String(), "rename from") {
		t.Fatal("the patch detects a rename, which git versions do differently")
	}
	file := filepath.Join(t.TempDir(), "run.patch")
	if err := os.WriteFile(file, patch.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repository, "checkout", "-q", base)
	runGit(t, repository, "apply", "--cached", "--whitespace=nowarn", file)
	if tree := strings.TrimSpace(gitOutput(t, repository, "write-tree")); tree != digest.Tree {
		t.Fatalf("the patch gives tree %s, want %s", tree, digest.Tree)
	}
	empty, err := DigestPatch(ctx, repository, base, base)
	if nothing := sha256.Sum256(nil); err != nil || empty.SHA256 != hex.EncodeToString(nothing[:]) {
		t.Fatalf("no changes hash to %+v, %v; want the hash of nothing", empty, err)
	}
	if _, err := DigestPatch(ctx, repository, "--output=x", head); err == nil {
		t.Fatal("a revision that is a flag was accepted")
	}
}

// hostileConfig sets everything that changes how git writes a diff.
var hostileConfig = [][2]string{
	{"diff.noprefix", "true"}, {"diff.mnemonicPrefix", "true"}, {"diff.renames", "copies"}, {"diff.context", "9"}, {"diff.interHunkContext", "20"},
	{"diff.algorithm", "patience"}, {"diff.indentHeuristic", "false"}, {"diff.suppressBlankEmpty", "true"}, {"diff.submodule", "log"},
	{"diff.external", "false"}, {"diff.odd.xfuncname", "^(.*println.*)$"}, {"diff.odd.textconv", "false"}, {"diff.relative", "true"},
	{"color.ui", "always"}, {"color.diff", "always"}, {"core.quotePath", "false"}, {"core.abbrev", "5"},
}

// It sets the environment, so it cannot be parallel.
func TestAPatchHashIgnoresEverythingGitIsConfiguredWith(t *testing.T) {
	ctx := context.Background()
	repository, base, head := patchFixture(t)
	want, err := DigestPatch(ctx, repository, base, head)
	if err != nil {
		t.Fatal(err)
	}
	check := func(when, path string) {
		t.Helper()
		if got, err := DigestPatch(ctx, path, base, head); err != nil || got != want {
			t.Errorf("%s the patch is %+v, %v; want %+v", when, got, err, want)
		}
	}
	plain := func() string {
		// Not gitOutput: a hostile configuration may fail the diff.
		command := exec.Command("git", "diff", base, head)
		command.Dir = repository
		output, _ := command.Output()
		return string(output)
	}
	before := plain()

	home := t.TempDir()
	global, attributes, order := filepath.Join(home, "gitconfig"), filepath.Join(home, "attributes"), filepath.Join(home, "order")
	for path, content := range map[string]string{global: "", attributes: "*.go diff=odd\n*.txt binary\n", order: "renamed.txt\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	settings := append([][2]string{{"core.attributesFile", attributes}, {"diff.orderFile", order}}, hostileConfig...)
	for _, setting := range settings {
		runGit(t, repository, "config", "--file", global, setting[0], setting[1])
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	if plain() == before {
		t.Fatal("the hostile configuration changes nothing, so this test shows nothing")
	}
	check("with a hostile global configuration", repository)

	t.Setenv("GIT_DIFF_OPTS", "--unified=1")
	t.Setenv("GIT_EXTERNAL_DIFF", "false")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "diff.noprefix")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	check("with a hostile environment", repository)

	for _, setting := range settings {
		runGit(t, repository, "config", setting[0], setting[1])
	}
	info := filepath.Join(repository, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(info, "attributes"), filepath.Join(repository, ".gitattributes")} {
		if err := os.WriteFile(path, []byte("*.go diff=odd\n*.txt binary\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check("with a hostile repository and checkout", repository)

	worktree := filepath.Join(t.TempDir(), "worktree")
	runGit(t, repository, "worktree", "add", "-q", "--detach", worktree, base)
	check("from another worktree", worktree)
}

// The bytes are the same on every platform and with every git, so the hash is
// one constant. It has no binary file, whose changes git compresses, since
// the zlib a git was built with decides those bytes.
func TestAPatchHashIsTheSameEverywhere(t *testing.T) {
	t.Parallel()
	repository := t.TempDir()
	runGit(t, repository, "init", "-q")
	identity := []string{"-c", "user.name=Inkuna Test", "-c", "user.email=inkuna@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}
	for _, content := range []string{"one\ntwo\nthree\n", "one\n2\nthree\r\nfour"} {
		if err := os.WriteFile(filepath.Join(repository, "file.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, repository, append(identity, "add", "-A")...)
		runGit(t, repository, append(identity, "commit", "-qm", "change")...)
	}
	digest, err := DigestPatch(context.Background(), repository, "HEAD~1", "HEAD")
	if want := "87cbb498fdaac9c2af7c6e3608ff723c6336f189b4419e4c35d886e63ea92ce0"; err != nil || digest.SHA256 != want {
		t.Fatalf("the patch hashes to %s, %v; want %s", digest.SHA256, err, want)
	}
}

func TestAPatchIsReadFromASHA256Repository(t *testing.T) {
	t.Parallel()
	repository := t.TempDir()
	command := exec.Command("git", "init", "-q", "--object-format=sha256")
	command.Dir = repository
	if output, err := command.CombinedOutput(); err != nil {
		t.Skipf("install a git that can make SHA-256 repositories to run this: %v: %s", err, output)
	}
	identity := []string{"-c", "user.name=Inkuna Test", "-c", "user.email=inkuna@example.invalid", "-c", "commit.gpgsign=false"}
	for _, content := range []string{"one\n", "two\n"} {
		if err := os.WriteFile(filepath.Join(repository, "file.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, repository, "add", "-A")
		runGit(t, repository, append(identity, "commit", "-qm", content)...)
	}
	digest, err := DigestPatch(context.Background(), repository, "HEAD~1", "HEAD")
	if err != nil || len(digest.Tree) != 64 {
		t.Fatalf("digest = %+v, %v", digest, err)
	}
}
