package seeded

import (
	"slices"
	"testing"
)

// Two generators from the seed give the same input, which is what makes a
// benchmark's work the same from run to run.
func TestRandRepeatsTheSameSequence(t *testing.T) {
	t.Parallel()
	vocabulary := []string{"alpha", "beta", "gamma", "delta"}
	first, second := Words(Rand(), vocabulary, 32), Words(Rand(), vocabulary, 32)
	if !slices.Equal(first, second) {
		t.Fatalf("two generators from the seed differ:\n%v\n%v", first, second)
	}
	if slices.Equal(first, Words(Rand(), vocabulary[:1], 32)) {
		t.Fatal("the vocabulary did not change the words")
	}
}
