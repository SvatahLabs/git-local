package cli

import (
	"fmt"

	"github.com/SvatahLabs/git-local/internal/contextsync"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/spf13/cobra"
)

// syncCommand merges the mirrored context paths of a linked worktree with the
// main checkout (experimental).
func syncCommand() *cobra.Command {
	var outboundOnly, dryRun, noSnapshot, ignoreSeedJournal bool
	var writer string
	command := &cobra.Command{Use: "sync", Short: "Merge this worktree's mirrored paths with the main checkout (experimental)", Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return inspectCommand(c, func(r *gitexec.Runner, cwd string) error {
				result, err := contextsync.Run(c.Context(), r, cwd, contextsync.Options{Inbound: !outboundOnly, DryRun: dryRun, Snapshot: !noSnapshot, Writer: writer, IgnoreSeedJournal: ignoreSeedJournal})
				return reportSync(c, result, !outboundOnly, err)
			})
		},
	}
	command.Flags().BoolVar(&outboundOnly, "outbound-only", false, "Carry only this worktree's changes to the main checkout; never rewrite a file here")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "Show what the sync would do without writing")
	command.Flags().BoolVar(&noSnapshot, "no-snapshot", false, "Don't snapshot the sides that changed")
	command.Flags().BoolVar(&ignoreSeedJournal, "ignore-seed-journal", false, "Run a first sync whose seed journal can't be read, without the seed's versions of the files")
	command.Flags().StringVar(&writer, "writer", "", "Writer ID for the snapshots (default "+contextsync.DefaultWriter+")")
	return command
}

func reportSync(c *cobra.Command, result contextsync.Result, inbound bool, err error) error {
	if setJSON(c, result, result.Warnings...) {
		return err
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(c.ErrOrStderr(), "Warning:", warning)
	}
	if err != nil {
		return err
	}
	out := c.OutOrStdout()
	lines := 0
	for _, group := range []struct {
		label string
		paths []string
	}{{"to main", result.Outbound}, {"from main", result.Inbound}, {"merged", result.Merged}, {"skipped, changed during the sync", result.Skipped}} {
		for _, p := range group.paths {
			fmt.Fprintf(out, "%s: %s\n", group.label, p)
			lines++
		}
	}
	for _, conflict := range result.Conflicts {
		switch {
		case conflict.Reason != "":
			fmt.Fprintf(out, "conflict: %s (not carried: %s)\n", conflict.Path, conflict.Reason)
		case conflict.Copy == "":
			fmt.Fprintf(out, "conflict: %s (main kept its version; this worktree deleted the file)\n", conflict.Path)
		case !inbound:
			// --outbound-only writes the copy in main only (configtx decide).
			fmt.Fprintf(out, "conflict: %s (main kept its version; this worktree's is in the main checkout as %s, and the next full sync brings it here)\n", conflict.Path, conflict.Copy)
		default:
			fmt.Fprintf(out, "conflict: %s (main kept its version; this worktree's is %s)\n", conflict.Path, conflict.Copy)
		}
		lines++
	}
	for _, write := range result.MainOnlyWrites {
		fmt.Fprintf(out, "main-only, not carried (%s): %s\n", write.Change, write.Path)
		lines++
	}
	if lines == 0 {
		_, err = fmt.Fprintln(out, "Mirrored paths are in step.")
	}
	return err
}
