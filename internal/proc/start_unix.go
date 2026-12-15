//go:build !windows

package proc

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// start starts command. On Windows it also joins a job that ends with
// Inkuna, when inJob is set; elsewhere, what a crash left running ends at
// the next start (EndLeftOver).
func start(command *exec.Cmd, inJob bool) error {
	return command.Start()
}

// terminateOne asks the command's own process to stop, and nothing it
// started. A process that has already ended is not an error.
func terminateOne(command *exec.Cmd) error {
	if command.Process == nil {
		return nil
	}
	err := command.Process.Signal(syscall.SIGTERM)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
