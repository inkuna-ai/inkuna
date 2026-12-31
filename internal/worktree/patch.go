package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/proc"
)

// PatchDigest names the patch between two commits.
type PatchDigest struct {
	// SHA256 is over the bytes WritePatch writes.
	SHA256 string
	// Tree is the git tree of the later commit, which applying the patch to
	// the earlier one gives.
	Tree string
}

// patchArgs are the one diff a patch's hash is over (ADR-022). A change to
// them changes the hash of every patch, so stored hashes would no longer
// match the patch written for them.
var patchArgs = []string{
	"diff", "--binary", "--full-index", "--no-renames", "--no-color", "--no-ext-diff", "--no-textconv", "-U3", "--inter-hunk-context=0",
	"--diff-algorithm=myers", "--indent-heuristic", "--src-prefix=a/", "--dst-prefix=b/", "--submodule=short", "--ignore-submodules=none",
}

// DigestPatch hashes the patch from base to head in the repository at path.
func DigestPatch(ctx context.Context, path, base, head string) (PatchDigest, error) {
	sum := sha256.New()
	if err := WritePatch(ctx, path, base, head, sum); err != nil {
		return PatchDigest{}, err
	}
	tree, err := git(ctx, path, "rev-parse", "--verify", "--end-of-options", head+"^{tree}")
	if err != nil {
		return PatchDigest{}, err
	}
	return PatchDigest{SHA256: hex.EncodeToString(sum.Sum(nil)), Tree: lastLine(tree)}, nil
}

// lastLine is output's last line: before git 2.30, rev-parse printed
// --end-of-options back before its answer.
func lastLine(output string) string {
	return output[strings.LastIndex(output, "\n")+1:]
}

// WritePatch writes the patch from commit base to commit head to writer: the
// same bytes for the same commits whatever the person, the machine, or the
// repository's checkout has configured.
//
// Flags alone cannot promise that. A repository's own configuration, its
// info/attributes, and the .gitattributes of whichever checkout git runs in
// all change a diff. So git runs in an empty repository of its own that
// only borrows this one's objects, and reads no other configuration.
func WritePatch(ctx context.Context, path, base, head string, writer io.Writer) error {
	for _, revision := range []string{base, head} {
		if strings.TrimSpace(revision) == "" || strings.HasPrefix(revision, "-") {
			return fmt.Errorf("invalid revision %q", revision)
		}
	}
	commits := make([]string, 0, 2)
	for _, revision := range []string{base, head} {
		commit, err := git(ctx, path, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
		if err != nil {
			return err
		}
		commits = append(commits, lastLine(commit))
	}
	objects, err := git(ctx, path, "rev-parse", "--git-path", "objects")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(objects) {
		objects = filepath.Join(path, objects)
	}
	if objects, err = filepath.Abs(objects); err != nil {
		return err
	}
	directory, err := os.MkdirTemp("", "inkuna-patch-")
	if err != nil {
		return fmt.Errorf("prepare a patch: %w", err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	repository, nothing := filepath.Join(directory, "patch.git"), filepath.Join(directory, "none")
	environment := isolatedEnvironment(nothing)
	run := func(output io.Writer, extra []string, args ...string) error {
		command := proc.Command(ctx, "git", args...)
		command.Dir, command.Env = directory, append(append([]string(nil), environment...), extra...)
		var stderr bytes.Buffer
		command.Stdout, command.Stderr = output, &stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	initialize := []string{"init", "-q", "--bare", "--template="}
	// A SHA-256 repository's objects are read only by one of its own kind.
	if len(commits[0]) == sha256.Size*2 {
		initialize = append(initialize, "--object-format=sha256")
	}
	if err := run(io.Discard, nil, append(initialize, repository)...); err != nil {
		return err
	}
	// The global attributes file is read even without a global configuration,
	// so it is pointed at nothing too.
	args := append([]string{"--git-dir=" + repository, "-c", "core.attributesFile=" + nothing}, patchArgs...)
	if err := run(writer, []string{"GIT_OBJECT_DIRECTORY=" + objects}, append(args, commits[0], commits[1], "--")...); err != nil {
		return fmt.Errorf("diff %s and %s: %w", commits[0], commits[1], err)
	}
	return nil
}

// isolatedEnvironment is Inkuna's environment without anything that
// configures git but where its programs are, reading the file missing, which
// does not exist, as the person's configuration.
func isolatedEnvironment(missing string) []string {
	environment := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(strings.ToUpper(entry), "=")
		if strings.HasPrefix(name, "GIT_") && name != "GIT_EXEC_PATH" {
			continue
		}
		environment = append(environment, entry)
	}
	return append(environment, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+missing, "GIT_ATTR_NOSYSTEM=1", "LC_ALL=C")
}
