//go:build !race

package app

// raceDetector says whether the tests were built with -race, which makes
// memory-heavy work many times slower.
const raceDetector = false
