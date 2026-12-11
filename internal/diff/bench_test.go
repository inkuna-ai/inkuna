package diff

import (
	"fmt"
	"strings"
	"testing"

	"github.com/inkuna-ai/inkuna/internal/testutil/seeded"
)

// benchmarkChange is a seeded Go file of 3,000 lines, the same file with
// every 25th line rewritten, and the unified patch git diff -U3 writes
// between them: 120 hunks of one changed line each.
func benchmarkChange() (string, string, []byte) {
	random := seeded.Rand()
	vocabulary := []string{"result", "err", "store", "ctx", "event", "run", "step", "plan", "return", "nil", "len", "append", "fmt.Errorf"}
	const total, every = 3_000, 25
	oldLines, newLines := make([]string, total), make([]string, total)
	for index := range oldLines {
		words := seeded.Words(random, vocabulary, 3+random.IntN(6))
		oldLines[index] = fmt.Sprintf("\t%s := %s(%s) // %d", words[0], words[1], strings.Join(words[2:], ", "), index)
		newLines[index] = oldLines[index]
		if index%every == every/2 {
			changed := seeded.Words(random, vocabulary, len(words))
			newLines[index] = fmt.Sprintf("\t%s := %s(%s) // %d", words[0], changed[1], strings.Join(changed[2:], ", "), index)
		}
	}
	wrap := func(lines []string) string {
		return "package bench\n\nfunc generated() {\n" + strings.Join(lines, "\n") + "\n}\n"
	}
	// The body starts on line 4 of each version, after the package clause,
	// a blank line, and the function's opening line.
	const offset = 3
	var patch strings.Builder
	patch.WriteString("diff --git a/bench.go b/bench.go\nindex 1111111..2222222 100644\n--- a/bench.go\n+++ b/bench.go\n")
	for index := range oldLines {
		if oldLines[index] == newLines[index] {
			continue
		}
		start, end := max(index-3, 0), min(index+4, total)
		fmt.Fprintf(&patch, "@@ -%d,%d +%d,%d @@\n", start+offset+1, end-start, start+offset+1, end-start)
		for line := start; line < end; line++ {
			if line == index {
				fmt.Fprintf(&patch, "-%s\n+%s\n", oldLines[line], newLines[line])
				continue
			}
			fmt.Fprintf(&patch, " %s\n", oldLines[line])
		}
	}
	return wrap(oldLines), wrap(newLines), []byte(patch.String())
}

// BenchmarkRenderAPatch turns a Go file's unified patch into what the
// changes view shows: it parses the patch, highlights both versions of the
// file, and marks each line's spans and the words that changed, as Patch
// does once git has written the patch and the blobs.
func BenchmarkRenderAPatch(b *testing.B) {
	oldText, newText, patchText := benchmarkChange()
	lexer := lexerFor("bench.go")
	if lexer == nil {
		b.Fatal("no lexer for Go")
	}
	b.ReportAllocs()
	for b.Loop() {
		sections, err := parsePatch(patchText)
		if err != nil || len(sections) != 1 || len(sections[0].hunks) != 120 {
			b.Fatalf("parsed %d sections, err %v; want one with 120 hunks", len(sections), err)
		}
		patch := FilePatch{Hunks: sections[0].hunks}
		patch.markSpans(highlight(lexer, oldText), highlight(lexer, newText))
	}
}
