// Package carrier keeps a checkout's context paths carried and snapshotted
// for the life of a session (git local run, experimental). It runs on the
// host, outside any sandbox the session's command runs in: in a linked
// worktree each step syncs the mirrored paths with the main checkout
// (contextsync) and snapshots the checkout's selection; in the main checkout a
// step only snapshots. One carrier holds a workspace at a time.
package carrier

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SvatahLabs/git-local/internal/configtx"
	"github.com/SvatahLabs/git-local/internal/contextsync"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/history"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// DefaultWriter labels a carrier's snapshots when no writer is given.
const DefaultWriter = "git-local-run"

// DefaultInterval is the time between a carrier's steps.
const DefaultInterval = 30 * time.Second

// lockWait is how long a carrier waits for the workspace's carrier lock. A
// step of another carrier that holds it only while it syncs releases it
// within this time; a carrier that holds it for its whole life doesn't.
const lockWait = 3 * time.Second

// keepReports is how many run reports a workspace keeps.
const keepReports = 100

// snapshotMessage is the message of a carrier's snapshots of the checkout.
const snapshotMessage = "Local snapshot by git local run"

// Modes of a carrier.
const (
	ModeRun    = "run"
	ModeAttach = "attach"
)

// Report is what a carrier did, printed at its end and saved as JSON under
// the workspace's runs folder.
type Report struct {
	SchemaVersion  int                         `json:"schemaVersion"`
	Mode           string                      `json:"mode"`
	WorkspaceID    string                      `json:"workspaceId"`
	Root           string                      `json:"root"`
	MainCheckout   bool                        `json:"mainCheckout"`
	MainRoot       string                      `json:"mainRoot,omitempty"`
	Writer         string                      `json:"writer"`
	Interval       string                      `json:"interval"`
	Command        []string                    `json:"command,omitempty"`
	Arguments      int                         `json:"arguments,omitempty"`
	StartedAt      string                      `json:"startedAt"`
	EndedAt        string                      `json:"endedAt,omitempty"`
	ExitCode       *int                        `json:"exitCode,omitempty"`
	Syncs          int                         `json:"syncs"`
	Outbound       []string                    `json:"outbound"`
	Inbound        []string                    `json:"inbound"`
	Merged         []string                    `json:"merged"`
	Skipped        []string                    `json:"skipped"`
	Conflicts      []configtx.SyncConflict     `json:"conflicts"`
	MainOnlyWrites []contextsync.MainOnlyWrite `json:"mainOnlyWrites"`
	Snapshots      []string                    `json:"snapshots"`
	WorktreeGone   bool                        `json:"worktreeRemoved,omitempty"`
	Warnings       []string                    `json:"warnings"`
	Errors         []string                    `json:"errors"`
	Path           string                      `json:"reportPath,omitempty"`
}

// Carrier carries one checkout. Its methods are not safe for concurrent use.
type Carrier struct {
	r      *gitexec.Runner
	meta   *storage.Dir
	metaAt string
	lock   *storage.Lock
	linked bool
	idle   int
	seen   map[string]bool
	Report Report
}

// ErrWorktreeGone is returned by Tick once the carried worktree's folder is
// gone.
var ErrWorktreeGone = errors.New("the worktree was removed")

// Open takes the carrier lock of the workspace that holds cwd and returns its
// carrier. It refuses a checkout without an initialized workspace and a
// workspace another carrier holds.
func Open(ctx context.Context, r *gitexec.Runner, cwd, mode, writer string, interval time.Duration) (*Carrier, error) {
	w, err := Find(ctx, r, cwd)
	if err != nil {
		return nil, err
	}
	return OpenWorkspace(ctx, r, w, mode, writer, interval)
}

// Find returns the initialized workspace that holds cwd.
func Find(ctx context.Context, r *gitexec.Runner, cwd string) (workspace.Context, error) {
	var w workspace.Context
	err := configtx.ReadSelection(ctx, r, cwd, func(found workspace.Context, _ selection.State, _ []string, _ func() error) error {
		w = found
		return nil
	})
	return w, err
}

// OpenWorkspace takes the carrier lock of a workspace Find returned and
// returns its carrier.
func OpenWorkspace(ctx context.Context, r *gitexec.Runner, w workspace.Context, mode, writer string, interval time.Duration) (*Carrier, error) {
	if writer == "" {
		writer = DefaultWriter
	}
	if err := history.ValidateWriter(writer); err != nil {
		return nil, err
	}
	common, err := storage.OpenDir(w.Common)
	if err != nil {
		return nil, err
	}
	defer common.Close()
	wait, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	lock, err := common.Lock(wait, filepath.Join("gitlocal", "locks", "carrier-"+w.WorkspaceID+".lock"), false)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: another carrier (git local run, or git local run --attach) is carrying %s; stop it first", storage.ErrConflict, w.Root)
	}
	if err != nil {
		return nil, err
	}
	metaAt := filepath.Join(w.Common, "gitlocal")
	meta, err := storage.OpenDir(metaAt)
	if err != nil {
		lock.Close()
		return nil, err
	}
	c := &Carrier{r: r, meta: meta, metaAt: metaAt, lock: lock, linked: filepath.Clean(w.Admin) != filepath.Clean(w.Common), seen: map[string]bool{}}
	c.Report = Report{SchemaVersion: 1, Mode: mode, WorkspaceID: w.WorkspaceID, Root: w.Root, MainCheckout: !c.linked, Writer: writer, Interval: interval.String(),
		StartedAt: time.Now().UTC().Format(time.RFC3339), Outbound: []string{}, Inbound: []string{}, Merged: []string{}, Skipped: []string{},
		Conflicts: []configtx.SyncConflict{}, MainOnlyWrites: []contextsync.MainOnlyWrite{}, Snapshots: []string{}, Warnings: []string{}, Errors: []string{}}
	return c, nil
}

// Linked reports whether the carrier carries a linked worktree.
func (c *Carrier) Linked() bool { return c.linked }

// Step syncs a linked worktree with the main checkout, inbound too when
// inbound is set (otherwise it never rewrites a file in the worktree), then
// snapshots the checkout's selection. It records what it did in the report
// and returns whether it carried anything or the snapshot changed, and its
// first error. A path the sync holds on every pass (a symbolic link, a case
// clash, a file too large) and a conflict already reported carry nothing.
func (c *Carrier) Step(ctx context.Context, inbound bool) (bool, error) {
	var first error
	changed := false
	if c.linked {
		result, err := contextsync.Run(ctx, c.r, c.Report.Root, contextsync.Options{Inbound: inbound, Snapshot: true, Writer: c.Report.Writer})
		c.Report.Syncs++
		conflicts := c.record(result)
		changed = len(result.Outbound)+len(result.Merged)+len(result.Skipped)+conflicts > 0
		if err != nil {
			first = err
			c.note(&c.Report.Errors, "sync: "+err.Error())
		}
	}
	c.r.WalkStoresAgain()
	snap, err := history.CommitWithWriter(ctx, c.r, c.Report.Root, snapshotMessage, c.Report.Writer)
	if err != nil {
		if first == nil {
			first = err
		}
		c.note(&c.Report.Errors, "snapshot: "+err.Error())
	}
	for _, warning := range snap.Warnings {
		c.note(&c.Report.Warnings, warning)
	}
	if snap.Changed {
		c.Report.Snapshots = append(c.Report.Snapshots, snap.ID)
		changed = true
	}
	return changed, first
}

// Tick is one step while the session runs. In run mode it carries outbound
// only. In attach mode it carries inbound as well once the worktree has had
// no change for two steps, since a session the carrier didn't start may be
// editing a file. It returns ErrWorktreeGone once the worktree's folder is
// gone.
func (c *Carrier) Tick(ctx context.Context) error {
	if _, err := os.Stat(c.Report.Root); os.IsNotExist(err) {
		c.Report.WorktreeGone = true
		return ErrWorktreeGone
	}
	inbound := c.Report.Mode == ModeAttach && c.idle >= 2
	changed, err := c.Step(ctx, inbound)
	if changed || err != nil {
		c.idle = 0
	} else {
		c.idle++
	}
	return err
}

// Close takes the last step unless the worktree is gone; then it saves the
// report under the workspace's runs folder and releases the lock. In run mode
// the command has exited, so the last step syncs both ways. In attach mode
// the session may still be live, so it syncs inbound only when the worktree
// has been idle for two steps, as Tick does. It returns the last step's error.
func (c *Carrier) Close(ctx context.Context, exitCode *int) error {
	defer c.meta.Close()
	defer c.lock.Close()
	var err error
	if _, statErr := os.Stat(c.Report.Root); os.IsNotExist(statErr) {
		c.Report.WorktreeGone = true
	} else {
		_, err = c.Step(ctx, c.Report.Mode != ModeAttach || c.idle >= 2)
	}
	c.Report.ExitCode = exitCode
	c.Report.EndedAt = time.Now().UTC().Format(time.RFC3339)
	if saveErr := c.save(); saveErr != nil {
		c.note(&c.Report.Warnings, "could not save the run report: "+saveErr.Error())
	}
	return err
}

func (c *Carrier) save() error {
	dir := filepath.Join("workspaces", c.Report.WorkspaceID, "runs")
	if err := c.meta.MkdirAll(dir); err != nil {
		return err
	}
	name := filepath.Join(dir, time.Now().UTC().Format("20060102T150405.000000000Z")+"-"+strconv.Itoa(os.Getpid())+".json")
	c.Report.Path = filepath.Join(c.metaAt, name)
	if err := c.meta.WriteJSON(name, c.Report); err != nil {
		c.Report.Path = ""
		return err
	}
	entries, err := c.meta.ReadDir(dir)
	if err != nil {
		return nil
	}
	var reports []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") {
			reports = append(reports, entry.Name())
		}
	}
	sort.Strings(reports)
	for len(reports) > keepReports {
		_ = c.meta.Remove(filepath.Join(dir, reports[0]))
		reports = reports[1:]
	}
	return nil
}

// record adds a sync's result to the report: each path once per list, each
// conflict once, the latest list of main-only writes. It returns how many
// conflicts it hadn't seen before, not counting paths the sync can't carry.
func (c *Carrier) record(result contextsync.Result) int {
	fresh := 0
	if result.MainRoot != "" {
		c.Report.MainRoot = result.MainRoot
	}
	for _, list := range []struct {
		name string
		from []string
		to   *[]string
	}{{"outbound", result.Outbound, &c.Report.Outbound}, {"inbound", result.Inbound, &c.Report.Inbound}, {"merged", result.Merged, &c.Report.Merged}, {"skipped", result.Skipped, &c.Report.Skipped}} {
		for _, p := range list.from {
			if key := list.name + "\x00" + p; !c.seen[key] {
				c.seen[key] = true
				*list.to = append(*list.to, p)
			}
		}
	}
	for _, conflict := range result.Conflicts {
		if key := "conflict\x00" + conflict.Path + "\x00" + conflict.Copy + "\x00" + conflict.Reason; !c.seen[key] {
			c.seen[key] = true
			c.Report.Conflicts = append(c.Report.Conflicts, conflict)
			if conflict.Reason == "" {
				fresh++
			}
		}
	}
	if result.MainOnlyWrites != nil {
		c.Report.MainOnlyWrites = result.MainOnlyWrites
	}
	for _, id := range []string{result.MainSnapshot, result.WorktreeSnapshot} {
		if id != "" {
			c.Report.Snapshots = append(c.Report.Snapshots, id)
		}
	}
	for _, warning := range result.Warnings {
		c.note(&c.Report.Warnings, warning)
	}
	return fresh
}

// note appends message to list once.
func (c *Carrier) note(list *[]string, message string) {
	if key := "note\x00" + message; !c.seen[key] {
		c.seen[key] = true
		*list = append(*list, message)
	}
}
