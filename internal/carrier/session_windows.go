//go:build windows

package carrier

import "os"

// forwardedSignals holds Ctrl-C: the console delivers it to the command
// itself, so the carrier only keeps running until the command exits.
var forwardedSignals = []os.Signal{os.Interrupt}

func forward(os.Signal) bool { return false }

func exitStatus(state *os.ProcessState) int { return state.ExitCode() }
