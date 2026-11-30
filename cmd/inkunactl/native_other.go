//go:build !darwin

package main

// runNatively does nothing off macOS, which alone has Rosetta 2.
func runNatively() {}
