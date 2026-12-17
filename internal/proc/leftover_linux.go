package proc

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strconv"
	"syscall"
)

// markedProcesses lists the processes whose environment holds entry. A
// process of another user, or one that ended while it was read, cannot be
// read and is skipped.
func markedProcesses(entry string) ([]marked, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	want := []byte(entry)
	found := make([]marked, 0)
	for _, dirEntry := range entries {
		pid, err := strconv.Atoi(dirEntry.Name())
		if err != nil {
			continue
		}
		if variables, readable := environmentOf(pid); !readable || !holds(variables, want) {
			continue
		}
		pgid, err := syscall.Getpgid(pid)
		if err != nil {
			continue
		}
		found = append(found, marked{pid: pid, pgid: pgid})
	}
	return found, nil
}

// environmentOf reads a process's environment, which a process of another
// user, or one that has ended, does not show. A zombie's is empty.
//
// Linux's /proc/<pid>/environ returns 0 (EOF) without error once the process's
// address space tears down, so a small-buffer loop like os.ReadFile can return
// a truncated prefix of a dying process's environment. readCompleteEnviron
// reads in large chunks and checks that the address space is still readable
// after EOF so a partial read is treated as unreadable rather than unmarked.
func environmentOf(pid int) ([][]byte, bool) {
	file, err := os.Open("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return nil, false
	}
	defer func() { _ = file.Close() }()

	environ, ok := readCompleteEnviron(file)
	if !ok {
		return nil, false
	}
	variables := make([][]byte, 0, 32)
	for _, variable := range bytes.Split(environ, []byte{0}) {
		if len(variable) > 0 {
			variables = append(variables, variable)
		}
	}
	return variables, true
}

type environReader interface {
	io.Reader
	io.ReaderAt
}

// readCompleteEnviron reads a Linux /proc/<pid>/environ stream and rejects
// partial reads caused by the process exiting between Read calls.
func readCompleteEnviron(reader environReader) ([]byte, bool) {
	chunk := make([]byte, 64<<10)
	var environ []byte
	for {
		n, err := reader.Read(chunk)
		if n > 0 {
			environ = append(environ, chunk[:n]...)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false
		}
	}
	if len(environ) == 0 {
		return nil, true
	}
	if environ[len(environ)-1] != 0 {
		return nil, false
	}
	// An open /proc/<pid>/environ fd stays bound to the process's mm_struct.
	// Once exit_mm tears it down, ReadAt(0) returns 0 (EOF); if it still reads
	// a byte, the mm was live after the loop's EOF so the read was complete.
	var probe [1]byte
	if n, err := reader.ReadAt(probe[:], 0); (err != nil && !errors.Is(err, io.EOF)) || n == 0 {
		return nil, false
	}
	return environ, true
}
