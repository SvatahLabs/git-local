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

// forward reports whether to pass sig on to the command. A Ctrl-C typed in
// the terminal reaches the whole foreground process group, the command
// included, so passing it on would deliver it twice.
func forward(sig os.Signal) bool {
	if sig != os.Interrupt {
		return true
	}
	group, err := unix.IoctlGetInt(int(os.Stdin.Fd()), unix.TIOCGPGRP)
	return err != nil || group != unix.Getpgrp()
}

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}
