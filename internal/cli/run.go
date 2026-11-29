package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/SvatahLabs/git-local/internal/automatic"
	"github.com/SvatahLabs/git-local/internal/carrier"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/spf13/cobra"
)

// commandExit carries the exit status of the command git local run started,
// so git local exits with it.
type commandExit struct{ code int }

func (e commandExit) Error() string { return fmt.Sprintf("the command exited with status %d", e.code) }

// runCommand carries a session's context paths while a command runs, or
// while attached to checkouts whose sessions it didn't start (experimental).
func runCommand() *cobra.Command {
	var interval time.Duration
	var writer string
	var attach bool
	command := &cobra.Command{Use: "run [--interval 30s] [--writer <id>] -- <command> [args...] | run --attach [<checkout>...]",
		Short: "Carry and snapshot context paths while a command runs, or attach to running sessions (experimental)",
		Args: func(_ *cobra.Command, args []string) error {
			if interval < automatic.MinWatchInterval || interval > automatic.MaxWatchInterval {
				return usageError{errors.New("git local run requires --interval between 1s and 24h")}
			}
			if !attach && len(args) == 0 {
				return usageError{errors.New("git local run requires a command after --, or --attach")}
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			return inspectCommand(c, func(r *gitexec.Runner, cwd string) error {
				if attach {
					return attachCarriers(c, r, cwd, args, writer, interval)
				}
				return runCarrier(c, r, cwd, args, writer, interval)
			})
		},
	}
	command.Flags().SetInterspersed(false)
	command.Flags().DurationVar(&interval, "interval", carrier.DefaultInterval, "Time between syncs and snapshots (1s to 24h)")
	command.Flags().StringVar(&writer, "writer", "", "Writer ID for the snapshots (default "+carrier.DefaultWriter+")")
	command.Flags().BoolVar(&attach, "attach", false, "Carry the given checkouts (default: this one) until stopped, without starting a command")
	return command
}

func runCarrier(c *cobra.Command, r *gitexec.Runner, cwd string, args []string, writer string, interval time.Duration) error {
	ctx := c.Context()
	session, err := carrier.Open(ctx, r, cwd, carrier.ModeRun, writer, interval)
	if err != nil {
		return err
	}
	// Arguments may hold secrets (an API key, a token), so the report names
	// the program and counts its arguments.
	session.Report.Command, session.Report.Arguments = args[:1], len(args)-1
	// The stop signals stay handled until the process exits: Run forwards
	// them while the command runs, and afterwards they would cut the last
	// sync and lose the report.
	signal.Notify(make(chan os.Signal, 1), carrier.StopSignals()...)
	if session.Linked() {
		if _, err := session.Step(ctx, true); err != nil {
			session.Abort()
			return fmt.Errorf("the first sync failed, so %s was not started: %w", args[0], err)
		}
	}
	code, runErr := session.Run(ctx, cwd, interval, args)
	var exitCode *int
	if runErr == nil {
		exitCode = &code
	}
	finalErr := session.Close(context.WithoutCancel(ctx), exitCode)
	reports := []carrier.Report{session.Report}
	if !setJSON(c, map[string]any{"reports": reports}) {
		printCarrierReports(c.ErrOrStderr(), reports)
	}
	switch {
	case runErr != nil:
		return fmt.Errorf("start %s: %w", args[0], runErr)
	case code != 0:
		return commandExit{code}
	case finalErr != nil:
		return fmt.Errorf("the last sync failed: %w", finalErr)
	}
	return nil
}

func attachCarriers(c *cobra.Command, r *gitexec.Runner, cwd string, args []string, writer string, interval time.Duration) error {
	// An attached carrier runs until stopped: the first stop signal ends the
	// loop and the last step still runs; a second one ends the process.
	ctx, stopSignals := signal.NotifyContext(c.Context(), carrier.StopSignals()...)
	defer stopSignals()
	go func() {
		<-ctx.Done()
		stopSignals()
	}()
	steps := context.WithoutCancel(ctx)
	if len(args) == 0 {
		args = []string{cwd}
	}
	// Each checkout is attached on its own: one named twice is carried once,
	// and one that can't be attached (busy, not initialized, its first sync
	// failed) is skipped with a warning while the others are carried. The
	// session is live, so the first step syncs outbound only.
	var live []*carrier.Carrier
	var firstErr error
	var notAttached []string
	attached := map[string]bool{}
	for _, arg := range args {
		path := arg
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		w, err := carrier.Find(ctx, r, path)
		if err == nil && attached[w.WorkspaceID] {
			continue
		}
		var session *carrier.Carrier
		if err == nil {
			session, err = carrier.OpenWorkspace(ctx, r, w, carrier.ModeAttach, writer, interval)
		}
		if err == nil && session.Linked() {
			if _, err = session.Step(steps, false); err != nil {
				session.Abort()
				err = fmt.Errorf("the first sync failed: %w", err)
			}
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("attach %s: %w", arg, err)
			}
			warning := fmt.Sprintf("not attached to %s: %v", path, err)
			notAttached = append(notAttached, warning)
			if !jsonEnabled(c) {
				fmt.Fprintln(c.ErrOrStderr(), "warning:", warning)
			}
			continue
		}
		attached[w.WorkspaceID] = true
		live = append(live, session)
	}
	if len(live) == 0 {
		setJSON(c, map[string]any{"reports": []carrier.Report{}}, notAttached...)
		return firstErr
	}
	var reports []carrier.Report
	var finalErr error
	stop := errors.New("every attached worktree was removed")
	first := true
	loopErr := automatic.Repeat(ctx, interval, func() error {
		if first {
			first = false
			return nil
		}
		kept := live[:0]
		for _, session := range live {
			if err := session.Tick(steps); errors.Is(err, carrier.ErrWorktreeGone) {
				_ = session.Close(steps, nil)
				reports = append(reports, session.Report)
				continue
			}
			kept = append(kept, session)
		}
		live = kept
		if len(live) == 0 {
			return stop
		}
		return nil
	})
	for _, session := range live {
		if err := session.Close(steps, nil); err != nil && finalErr == nil {
			finalErr = fmt.Errorf("the last sync of %s failed: %w", session.Report.Root, err)
		}
		reports = append(reports, session.Report)
	}
	if !setJSON(c, map[string]any{"reports": reports}, notAttached...) {
		printCarrierReports(c.ErrOrStderr(), reports)
	}
	if loopErr != nil && !errors.Is(loopErr, stop) {
		return loopErr
	}
	return finalErr
}

// printCarrierReports prints what each carrier did.
func printCarrierReports(out io.Writer, reports []carrier.Report) {
	for _, report := range reports {
		what := "carried " + report.Root
		if report.MainCheckout {
			what = "snapshotted " + report.Root + " (the main checkout: nothing to carry)"
		}
		ended := "detached"
		switch {
		case report.WorktreeGone:
			ended = "the worktree was removed"
		case report.ExitCode != nil:
			ended = fmt.Sprintf("%s exited with status %d", report.Command[0], *report.ExitCode)
		case len(report.Command) != 0:
			ended = report.Command[0] + " could not be started"
		}
		fmt.Fprintf(out, "git local run: %s; %d syncs, %d snapshots; %s.\n", what, report.Syncs, len(report.Snapshots), ended)
		for _, group := range []struct {
			label string
			paths []string
		}{{"to main", report.Outbound}, {"from main", report.Inbound}, {"merged", report.Merged}, {"skipped, changed during a sync", report.Skipped}} {
			for _, p := range group.paths {
				fmt.Fprintf(out, "%s: %s\n", group.label, p)
			}
		}
		for _, conflict := range report.Conflicts {
			switch {
			case conflict.Reason != "":
				fmt.Fprintf(out, "conflict: %s (not carried: %s)\n", conflict.Path, conflict.Reason)
			case conflict.Copy == "":
				fmt.Fprintf(out, "conflict: %s (main kept its version; this worktree deleted the file)\n", conflict.Path)
			default:
				fmt.Fprintf(out, "conflict: %s (main kept its version; this worktree's is %s)\n", conflict.Path, conflict.Copy)
			}
		}
		for _, write := range report.MainOnlyWrites {
			fmt.Fprintf(out, "main-only, not carried (%s): %s\n", write.Change, write.Path)
		}
		for _, warning := range report.Warnings {
			fmt.Fprintln(out, "warning:", warning)
		}
		for _, failure := range report.Errors {
			fmt.Fprintln(out, "error:", failure)
		}
		if report.Path != "" {
			fmt.Fprintln(out, "report:", report.Path)
		}
	}
}
