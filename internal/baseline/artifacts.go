package baseline

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/inkuna-ai/inkuna/internal/storage"
)

// Artifacts are checksums of what task build made on the measuring
// machine, beside the checksums the newest release published.
type Artifacts struct {
	// Reproducible is whether another machine building the same commit
	// would get the same bytes. Builds drop the build machine's paths
	// (-trimpath), but no build on another machine has been compared, so it
	// stays false and Local identifies this build only.
	Reproducible bool       `json:"reproducible"`
	Local        []Artifact `json:"local"`
	Release      Release    `json:"release"`
}

// Artifact is one build output. A directory's checksum is of its manifest:
// each file's slash-separated path and SHA-256, one per line, sorted.
type Artifact struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	Files  int    `json:"files,omitempty"`
}

// Release is a published release's SHA256SUMS, kept under
// baseline/release/<tag>/ so the baseline is recorded offline.
type Release struct {
	Tag   string        `json:"tag"`
	Files []ReleaseFile `json:"files"`
}

// ReleaseFile is one download and its published checksum.
type ReleaseFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

func readArtifacts(root string) (Artifacts, error) {
	binary := "inkunactl"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	result := Artifacts{}
	for _, name := range []string{filepath.Join("bin", binary), filepath.Join("ui", "dist")} {
		artifact, err := checksum(root, name)
		if err != nil {
			return Artifacts{}, fmt.Errorf("checksum %s, which task build makes: %w", name, err)
		}
		result.Local = append(result.Local, artifact)
	}
	releases, err := filepath.Glob(filepath.Join(root, Directory, "release", "v*", "SHA256SUMS"))
	if err != nil || len(releases) != 1 {
		return Artifacts{}, fmt.Errorf("expected one baseline/release/<tag>/SHA256SUMS, found %d", len(releases))
	}
	file, err := os.Open(releases[0])
	if err != nil {
		return Artifacts{}, err
	}
	defer func() { _ = file.Close() }()
	if result.Release.Files, err = ReadSums(file); err != nil {
		return Artifacts{}, fmt.Errorf("read %s: %w", releases[0], err)
	}
	result.Release.Tag = filepath.Base(filepath.Dir(releases[0]))
	return result, nil
}

// checksum is a file's SHA-256 and size, or a directory's manifest checksum
// with its total size and file count.
func checksum(root, name string) (Artifact, error) {
	full := filepath.Join(root, name)
	info, err := os.Stat(full)
	if err != nil {
		return Artifact{}, err
	}
	artifact := Artifact{Path: filepath.ToSlash(name)}
	if !info.IsDir() {
		sum, err := fileSum(full)
		if err != nil {
			return Artifact{}, err
		}
		artifact.SHA256, artifact.Bytes = sum, info.Size()
		return artifact, nil
	}
	var lines []string
	err = filepath.WalkDir(full, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		sum, err := fileSum(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(full, path)
		if err != nil {
			return err
		}
		lines = append(lines, filepath.ToSlash(relative)+" "+sum+"\n")
		artifact.Bytes += info.Size()
		artifact.Files++
		return nil
	})
	if err != nil {
		return Artifact{}, err
	}
	slices.Sort(lines)
	manifest := sha256.Sum256([]byte(strings.Join(lines, "")))
	artifact.SHA256 = hex.EncodeToString(manifest[:])
	return artifact, nil
}

func fileSum(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

var sumLine = regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`)

// ReadSums reads a sha256sum listing, as release.yml publishes it.
func ReadSums(listing io.Reader) ([]ReleaseFile, error) {
	var files []ReleaseFile
	scanner := bufio.NewScanner(listing)
	for scanner.Scan() {
		if scanner.Text() == "" {
			continue
		}
		match := sumLine.FindStringSubmatch(scanner.Text())
		if match == nil {
			return nil, fmt.Errorf("malformed checksum line %q", scanner.Text())
		}
		files = append(files, ReleaseFile{Name: match[2], SHA256: match[1]})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("the listing has no checksums")
	}
	return files, nil
}

// Migrations are the database migrations this build applies, each with the
// checksum of its file, so a changed migration shows as a changed baseline.
type Migrations struct {
	Latest string      `json:"latest"`
	Count  int         `json:"count"`
	Files  []Migration `json:"files"`
}

// Migration is one migration file.
type Migration struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

func readMigrations(root string) (Migrations, error) {
	names := storage.Migrations()
	result := Migrations{Latest: storage.LatestMigration(), Count: len(names)}
	for _, name := range names {
		sum, err := fileSum(filepath.Join(root, "internal", "storage", "migrations", name))
		if err != nil {
			return Migrations{}, fmt.Errorf("checksum migration %s: %w", name, err)
		}
		result.Files = append(result.Files, Migration{Name: name, SHA256: sum})
	}
	return result, nil
}
