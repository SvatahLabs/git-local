//go:build !windows

package carrier

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// forwardedSignals are the signals that would end git-local: Ctrl-C, a
// supervisor's stop request and a closed terminal. The carrier passes them
// to the command and keeps running until the command exits.
var forwardedSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// forward reports whether to pass sig on to the command. While the carrier
// is in the foreground of its controlling terminal, a Ctrl-C typed there
// reaches the whole process group, the command included, so passing it on
// would deliver it twice. The controlling terminal is asked, not standard
// input, which may be a pipe or a file.
func forward(sig os.Signal) bool {
	return sig != os.Interrupt || !terminalForeground()
}

// terminalForeground reports whether this process's group is the foreground
// group of its controlling terminal.
func terminalForeground() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	defer tty.Close()
	group, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	return err == nil && group == unix.Getpgrp()
}

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}
