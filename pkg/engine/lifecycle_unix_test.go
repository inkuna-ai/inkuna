//go:build !windows

package engine

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// processAlive reports whether pid is still a live (non-zombie) process.
func processAlive(pid int) bool {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			return false
		}
		stat := string(data)
		fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
		if len(fields) == 0 || fields[0] == "Z" || fields[0] == "X" {
			return false
		}
		return true
	}
	return syscall.Kill(pid, 0) == nil
}
