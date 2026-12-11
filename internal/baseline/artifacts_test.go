package baseline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A directory's checksum is of what it holds, not of the order its files
// were written in, and changes when any file does.
func TestADirectorysChecksumFollowsItsContent(t *testing.T) {
	t.Parallel()
	write := func(directory string, files ...string) {
		for _, name := range files {
			path := filepath.Join(directory, "dist", name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("content of "+name), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	first, second := t.TempDir(), t.TempDir()
	write(first, "index.html", "assets/app.js")
	write(second, "assets/app.js", "index.html")
	one, err := checksum(first, "dist")
	if err != nil {
		t.Fatal(err)
	}
	two, err := checksum(second, "dist")
	if err != nil {
		t.Fatal(err)
	}
	if one != two || one.Files != 2 || one.Path != "dist" {
		t.Fatalf("the same files gave %+v and %+v", one, two)
	}
	if err := os.WriteFile(filepath.Join(second, "dist", "index.html"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if three, _ := checksum(second, "dist"); three.SHA256 == one.SHA256 {
		t.Fatal("a changed file kept the checksum")
	}
}

func TestReadSumsReadsAReleasesListing(t *testing.T) {
	t.Parallel()
	listing := "4d3e7dc426cb8c9109c3840dd163d398f9047099486c7d646872b923bcf2116d  Inkuna-0.2.1-macos-universal.dmg\n" +
		"24ecfa7582392191b03769c90d9b91de726926e1d63a192bd2747c44f2847dc9 *inkunactl-0.2.1-macos-universal.tar.gz\n"
	files, err := ReadSums(strings.NewReader(listing))
	if err != nil || len(files) != 2 || files[1].Name != "inkunactl-0.2.1-macos-universal.tar.gz" || files[0].SHA256[:8] != "4d3e7dc4" {
		t.Fatalf("got %+v, %v", files, err)
	}
	for _, bad := range []string{"", "not a checksum  file\n", "4d3e  short.dmg\n"} {
		if _, err := ReadSums(strings.NewReader(bad)); err == nil {
			t.Errorf("read %q without an error", bad)
		}
	}
}

// The release the baseline compares against is committed, so recording a
// baseline needs no network.
func TestTheCommittedReleaseChecksumsRead(t *testing.T) {
	t.Parallel()
	matches, err := filepath.Glob(filepath.Join(root, Directory, "release", "v*", "SHA256SUMS"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one committed SHA256SUMS, found %v (%v)", matches, err)
	}
	file, err := os.Open(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := ReadSums(file); err != nil {
		t.Fatal(err)
	}
}
