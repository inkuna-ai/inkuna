package prereq

import "golang.org/x/sys/unix"

// Translated reports whether this process is an Intel build running under
// Rosetta 2 on Apple silicon. sysctl.proc_translated is 1 only then; it is
// 0 for a native process and does not exist on an Intel Mac.
func Translated() bool {
	translated, err := unix.SysctlUint32("sysctl.proc_translated")
	return err == nil && translated == 1
}
