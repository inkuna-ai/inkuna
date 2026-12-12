package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The default branch requires a code owner's review for the paths in
// .github/CODEOWNERS, and GitHub silently ignores a pattern that matches
// nothing. A security-critical package that is moved or renamed would then
// lose its required review without anyone noticing, so every entry names a
// path that exists, and an owner GitHub can resolve.
func TestCodeOwnersNameExistingPaths(t *testing.T) {
	data, err := os.ReadFile(".github/CODEOWNERS")
	if err != nil {
		t.Fatal(err)
	}
	owner := regexp.MustCompile(`^@[A-Za-z0-9-]+(/[A-Za-z0-9_.-]+)?$`)
	entries := 0
	for index, text := range strings.Split(string(data), "\n") {
		line := index + 1
		text = strings.TrimSpace(text)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		pattern, owners := fields[0], fields[1:]
		entries++
		if len(owners) == 0 {
			t.Errorf("CODEOWNERS:%d: %s has no owner, which removes its code owner", line, pattern)
		}
		for _, name := range owners {
			if !owner.MatchString(name) {
				t.Errorf("CODEOWNERS:%d: owner %q is not @user or @org/team", line, name)
			}
		}
		// Anchored literal paths only: a glob could match nothing as quietly
		// as a stale path does.
		if !strings.HasPrefix(pattern, "/") || strings.ContainsAny(pattern, "*?[!") {
			t.Errorf("CODEOWNERS:%d: %s: name a path from the repository root, without wildcards", line, pattern)
			continue
		}
		path := strings.TrimPrefix(pattern, "/")
		info, err := os.Stat(strings.TrimSuffix(path, "/"))
		switch {
		case err != nil:
			t.Errorf("CODEOWNERS:%d: %s does not exist", line, pattern)
		case strings.HasSuffix(path, "/") != info.IsDir():
			t.Errorf("CODEOWNERS:%d: %s: end a directory with /, and only a directory", line, pattern)
		}
	}
	if entries == 0 {
		t.Fatal("CODEOWNERS names no paths")
	}
}
