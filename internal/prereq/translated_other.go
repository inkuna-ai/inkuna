//go:build !darwin

package prereq

// Translated reports whether this process runs under Rosetta 2, which only
// macOS has.
func Translated() bool { return false }
