// Package contextsync carries the mirrored context paths of a linked worktree
// to and from the main checkout (git local sync, experimental). The merge and
// its journal live in configtx; this package reads the first sync's bases
// from the seed snapshot, reports writes to main-only paths, and snapshots
// each side that changed.
package contextsync

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/SvatahLabs/git-local/internal/configtx"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/history"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/storage"
)

// DefaultWriter labels the snapshots a sync takes when no writer is given.
const DefaultWriter = "git-local-sync"

// Options controls Run. Inbound also writes main's changes into the
// worktree; Snapshot records each side that changed.
type Options struct {
	Inbound  bool
	DryRun   bool
	Snapshot bool
	Writer   string
	// IgnoreSeedJournal runs a first sync whose seed journal can't be read,
	// without the seed's versions of the files; otherwise it is refused.
	IgnoreSeedJournal bool
}

// MainOnlyWrite is a worktree file under a main-only path that differs from
// both the main checkout and the seed: a write that is never carried.
type MainOnlyWrite struct {
	Path   string `json:"path"`
	Change string `json:"change"`
}

// Result reports a sync.
type Result struct {
	configtx.SyncResult
	MainOnlyWrites   []MainOnlyWrite `json:"mainOnlyWrites"`
	MainSnapshot     string          `json:"mainSnapshot,omitempty"`
	WorktreeSnapshot string          `json:"worktreeSnapshot,omitempty"`
}

func covered(entries []roles.Entry, p string) bool {
	_, ok := roles.Set{Roles: entries}.Lookup(p)
	return ok
}

// Run syncs the worktree that holds cwd. Its result's lists are never nil,
// even with an error.
func Run(ctx context.Context, r *gitexec.Runner, cwd string, opts Options) (Result, error) {
	result, err := run(ctx, r, cwd, opts)
	fill(&result)
	return result, err
}

// fill gives the result's nil lists an empty value, so JSON shows [].
func fill(result *Result) {
	for _, list := range []*[]string{&result.Outbound, &result.Inbound, &result.Merged, &result.Skipped} {
		if *list == nil {
			*list = []string{}
		}
	}
	if result.Conflicts == nil {
		result.Conflicts = []configtx.SyncConflict{}
	}
	if result.MainOnlyWrites == nil {
		result.MainOnlyWrites = []MainOnlyWrite{}
	}
}

func run(ctx context.Context, r *gitexec.Runner, cwd string, opts Options) (Result, error) {
	result := Result{MainOnlyWrites: []MainOnlyWrite{}}
	if opts.Writer == "" {
		opts.Writer = DefaultWriter
	}
	if err := history.ValidateWriter(opts.Writer); err != nil {
		return result, err
	}
	info, err := configtx.ReadSyncInfo(ctx, r, cwd)
	if err != nil {
		return result, err
	}
	if info.Stateless && info.SeedUnreadable != "" && !opts.IgnoreSeedJournal && !opts.DryRun {
		return result, fmt.Errorf("%w: could not read the seed journal %s; a first sync without it could undo changes made in the main checkout since the seed. Restore the journal, or run git local sync --ignore-seed-journal to sync without the seed's versions of the files", storage.ErrConflict, info.SeedUnreadable)
	}
	var seed *history.Snapshot
	if info.SeedSnapshot != "" {
		snapshot, e := history.Resolve(ctx, r, cwd, info.SeedSource, info.SeedSnapshot)
		if e != nil {
			return result, fmt.Errorf("read the seed snapshot %s: %w", info.SeedSnapshot, e)
		}
		seed = &snapshot
	}
	var bases, kept map[string][]byte
	if info.Stateless && seed != nil {
		bases, kept = map[string][]byte{}, map[string][]byte{}
		wt, e := storage.OpenDir(info.Root)
		if e != nil {
			return result, e
		}
		defer wt.Close()
		for p, file := range seed.Files {
			if file.Mode == "120000" || seed.Metadata.EncryptedDigests[p] != "" || !covered(info.Mirrored, p) {
				continue
			}
			data, e := history.Show(ctx, r, cwd, info.SeedSource, seed.ID, p)
			if e != nil {
				return result, e
			}
			// A file the seed kept (the worktree had its own copy) shares no
			// history with main's: its seed version is no base (configtx
			// decide). A file it wrote or found identical has that base even
			// when the worktree changed or deleted it since. A seed journal
			// from before identical files were recorded leaves only a file
			// still equal to its seed version to count as one.
			if !info.SeedCreated[p] && !info.SeedIdentical[p] {
				same, e := sameFile(wt, p, data)
				if e != nil {
					return result, e
				}
				if !same {
					kept[p] = data
					continue
				}
			}
			bases[p] = data
		}
	}
	result.SyncResult, err = configtx.Sync(ctx, r, cwd, configtx.SyncOptions{Inbound: opts.Inbound, DryRun: opts.DryRun, SeedBases: bases, SeedKept: kept})
	if err != nil {
		return result, err
	}
	if info.Stateless && info.SeedUnreadable != "" {
		result.Warnings = append(result.Warnings, "could not read the seed journal "+info.SeedUnreadable+"; this first sync ran without the seed's versions of the files: check that main's changes since the seed were kept")
	}
	result.MainOnlyWrites, err = mainOnlyWrites(ctx, info, seed)
	if err != nil {
		result.Warnings = append(result.Warnings, "could not list writes to main-only paths: "+err.Error())
	}
	if !opts.DryRun && opts.Snapshot {
		snapshot(ctx, r, &result, opts.Writer, info.Root)
	}
	return result, nil
}

func snapshot(ctx context.Context, r *gitexec.Runner, result *Result, writer, root string) {
	for _, side := range []struct {
		name, root string
		paths      []string
		id         *string
	}{{"main checkout", result.MainRoot, result.MainPaths, &result.MainSnapshot}, {"worktree", root, result.WorktreePaths, &result.WorktreeSnapshot}} {
		if len(side.paths) == 0 {
			continue
		}
		message := "sync: " + strings.Join(side.paths, ", ")
		if len(message) > 200 {
			cut := 200
			for cut > 0 && !utf8.RuneStart(message[cut]) {
				cut--
			}
			message = message[:cut]
		}
		snap, err := history.CommitScoped(ctx, r, side.root, message, writer, side.paths)
		if err != nil {
			result.Warnings = append(result.Warnings, "the "+side.name+" snapshot failed: "+err.Error()+"; run git local commit there")
			continue
		}
		*side.id = snap.ID
	}
}

func blobID(data []byte) string {
	h := sha1.New()
	h.Write([]byte("blob " + strconv.Itoa(len(data)) + "\x00"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func readFile(root, p string) ([]byte, bool, error) {
	full := filepath.Join(root, filepath.FromSlash(p))
	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	data, err := os.ReadFile(full)
	return data, err == nil, err
}

// mainOnlyWrites lists the worktree's writes under main-only paths: a file
// that differs from both main's current file and the seed's (added or
// modified), or a seeded file the worktree removed while main still has it
// (deleted). They are reported, never carried.
func mainOnlyWrites(ctx context.Context, info configtx.SyncInfo, seed *history.Snapshot) ([]MainOnlyWrite, error) {
	out := []MainOnlyWrite{}
	for _, e := range info.MainOnly {
		files, err := configtx.ListRoleFiles(ctx, info.Root, e)
		if err != nil {
			return out, err
		}
		present := map[string]bool{}
		for _, p := range files {
			present[p] = true
			wt, _, err := readFile(info.Root, p)
			if err != nil {
				return out, err
			}
			main, inMain, err := readFile(info.MainRoot, p)
			if err != nil {
				return out, err
			}
			if inMain && string(main) == string(wt) {
				continue
			}
			var seeded *history.SnapshotFile
			if seed != nil {
				if file, ok := seed.Files[p]; ok {
					seeded = &file
				}
			}
			if seeded != nil && seeded.ID == blobID(wt) {
				continue
			}
			change := "modified"
			if !inMain && seeded == nil {
				change = "added"
			}
			out = append(out, MainOnlyWrite{Path: p, Change: change})
		}
		if seed == nil {
			continue
		}
		for p, file := range seed.Files {
			if present[p] || file.Mode == "120000" || !e.Covers(p) {
				continue
			}
			if _, inMain, err := readFile(info.MainRoot, p); err != nil {
				return out, err
			} else if inMain {
				out = append(out, MainOnlyWrite{Path: p, Change: "deleted"})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Recover resumes or rolls back an interrupted sync.
func Recover(ctx context.Context, r *gitexec.Runner, cwd, id string, rollback bool) (Result, error) {
	result := Result{MainOnlyWrites: []MainOnlyWrite{}}
	var err error
	result.SyncResult, err = configtx.RecoverSync(ctx, r, cwd, id, rollback)
	fill(&result)
	return result, err
}

// sameFile reports whether the regular file p in d holds exactly data.
func sameFile(d *storage.Dir, p string, data []byte) (bool, error) {
	info, err := d.Lstat(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(data)) {
		return false, err
	}
	now, err := d.ReadFile(p, info.Size())
	if err != nil {
		return false, err
	}
	return bytes.Equal(now, data), nil
}
