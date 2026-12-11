// Package seeded gives benchmarks their generated inputs from one fixed
// seed, so every run measures the same work and a baseline can say which
// inputs it measured (docs/baseline.md).
package seeded

import "math/rand/v2"

// Seed is the seed every benchmark's generated input comes from. The
// baseline records it; changing it changes what the benchmarks measure, so
// a new baseline must be recorded with it.
const Seed uint64 = 20261210

// Rand returns a generator that starts from Seed, so two calls give the same
// sequence.
func Rand() *rand.Rand {
	return rand.New(rand.NewPCG(Seed, Seed))
}

// Words is a line of count words drawn from vocabulary, for generated text
// that looks like source.
func Words(random *rand.Rand, vocabulary []string, count int) []string {
	words := make([]string, count)
	for index := range words {
		words[index] = vocabulary[random.IntN(len(vocabulary))]
	}
	return words
}
