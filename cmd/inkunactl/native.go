package main

import "debug/macho"

// hasArm64 reports whether the file at path is a universal Mach-O binary
// with an arm64 slice. Only a universal build can be started under Rosetta
// 2 and still have a native slice to restart as: an Intel-only build has
// none, and an arm64-only build never runs under Rosetta.
func hasArm64(path string) bool {
	fat, err := macho.OpenFat(path)
	if err != nil {
		return false
	}
	defer func() { _ = fat.Close() }()
	for _, arch := range fat.Arches {
		if arch.Cpu == macho.CpuArm64 {
			return true
		}
	}
	return false
}
