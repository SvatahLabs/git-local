package carrier

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"time"

	"github.com/SvatahLabs/git-local/internal/automatic"
)

// StopSignals are the signals that stop an attached carrier, and that Run
// passes to its command. A signal ignored when the process started (nohup
// ignores SIGHUP) is left out: handling it would undo that, for the carrier
// and for the command it starts.
func StopSignals() []os.Signal {
	var watched []os.Signal
	for _, sig := range forwardedSignals {
		if !signal.Ignored(sig) {
			watched = append(watched, sig)
		}
	}
	return watched
}

// Abort releases the carrier without a last step or a report, for a carrier
// whose first step failed.
func (c *Carrier) Abort() {
	c.lock.Close()
	c.meta.Close()
}

// Run starts command in dir with this process's standard streams, forwards
// the signals that would end this process to it, and takes a Tick every
// interval until it exits. It returns the command's exit status: 128 plus
// the signal number when a signal ended it. The ticks never cancel a step
// half-way; the caller takes the last step with Close.
func (c *Carrier) Run(ctx context.Context, dir string, interval time.Duration, command []string) (int, error) {
	if len(command) == 0 {
		return 0, errors.New("no command to run")
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, StopSignals()...)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	stopForwarding := make(chan struct{})
	forwarding := make(chan struct{})
	go func() {
		defer close(forwarding)
		for {
			select {
			case sig := <-signals:
				if forward(sig) {
					_ = cmd.Process.Signal(sig)
				}
			case <-stopForwarding:
				return
			}
		}
	}()
	steps := context.WithoutCancel(ctx)
	loop, stopLoop := context.WithCancel(steps)
	looping := make(chan struct{})
	go func() {
		defer close(looping)
		first := true
		_ = automatic.Repeat(loop, interval, func() error {
			if first {
				first = false
				return nil
			}
			_ = c.Tick(steps)
			return nil
		})
	}()
	err := cmd.Wait()
	stopLoop()
	<-looping
	close(stopForwarding)
	<-forwarding
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return 0, err
	}
	return exitStatus(cmd.ProcessState), nil
}
