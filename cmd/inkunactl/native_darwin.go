package main

import (
	"os"
	"syscall"

	"github.com/inkuna-ai/inkuna/internal/prereq"
)

// archProgram picks the slice a universal binary runs as.
const archProgram = "/usr/bin/arch"

// runNatively restarts a universal inkunactl as arm64 when it was started
// under Rosetta 2, as it is from a terminal set to open using Rosetta. A
// program started from an Intel process runs as Intel where it can, so
// otherwise Homebrew refuses to install, every universal tool it checks
// runs translated, and the app it builds is Intel. When the restart cannot
// happen, inkunactl carries on as it is and the install says why.
func runNatively() {
	if !prereq.Translated() {
		return
	}
	executable, err := os.Executable()
	if err != nil || !hasArm64(executable) {
		return
	}
	argv := append([]string{"arch", "-arm64", executable}, os.Args[1:]...)
	// Exec returns only when it fails, which leaves this process running.
	_ = syscall.Exec(archProgram, argv, os.Environ())
}
