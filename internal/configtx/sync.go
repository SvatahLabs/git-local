package configtx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/secureblob"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/textmerge"
)

// A sync merges the mirrored paths of a linked worktree with the main
// checkout, three-way against the copy each file had at the last sync (its
// base). The bases live in workspaces/<id>/sync.json (path to SHA-256) and
// workspaces/<id>/sync-objects/<SHA-256>. Every sync that writes is one
// journal, transactions/sync-<id>.json, that git local recover resumes or rolls
// back.

// ConflictMarker separates a file's name from the label of a conflict copy:
// <file>.conflict-<workspace>-<n>. Files whose name contains it are never
// carried.
const ConflictMarker = ".conflict-"

const syncLimit = gitexec.MergeLimit

func syncPath(id string) string          { return "transactions/sync-" + id + ".json" }
func syncCompletedPath(id string) string { return "transactions/completed/sync-" + id + ".json" }
func syncStatePath(id string) string     { return filepath.Join("workspaces", id, "sync.json") }
func syncObjectsPath(id string) string   { return filepath.Join("workspaces", id, "sync-objects") }
func syncObjectPath(id, digest string) string {
	return filepath.Join(syncObjectsPath(id), digest)
}

// SyncOptions controls one sync. Inbound writes main's changes into the
// worktree; without it the sync only carries the worktree's changes out (the
// mode for a session that is running). SeedBases are the first sync's bases,
// read from the seed snapshot; they are used only while the worktree has no
// sync state.
type SyncOptions struct {
	Inbound   bool
	DryRun    bool
	SeedBases map[string][]byte
}

// SyncConflict names a file whose two sides clashed and the copy that holds
// the worktree's version (empty when the worktree deleted the file).
type SyncConflict struct {
	Path string `json:"path"`
	Copy string `json:"copy,omitempty"`
}

// SyncResult reports a sync. MainPaths and WorktreePaths are the role paths
// whose files changed on each side, for snapshots.
type SyncResult struct {
	WorkspaceID   string         `json:"workspaceId"`
	TransactionID string         `json:"transactionId,omitempty"`
	MainRoot      string         `json:"mainRoot"`
	Outbound      []string       `json:"outbound"`
	Inbound       []string       `json:"inbound"`
	Merged        []string       `json:"merged"`
	Conflicts     []SyncConflict `json:"conflicts"`
	Skipped       []string       `json:"skipped"`
	MainPaths     []string       `json:"-"`
	WorktreePaths []string       `json:"-"`
	Warnings      []string       `json:"-"`
}

type syncState struct {
	SchemaVersion int               `json:"schemaVersion"`
	Bases         map[string]string `json:"bases"`
}

// syncWrite replaces the file at Path on Side ("main" or "worktree") whose
// SHA-256 is Before ("" when absent) with the object After ("" removes it).
// A write whose file holds neither is refused, except the entry's worktree
// write (CAS), which is skipped instead.
type syncWrite struct {
	Side   string `json:"side"`
	Path   string `json:"path"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Mode   uint32 `json:"mode,omitempty"`
	CAS    bool   `json:"cas,omitempty"`
}

// syncEntry is one file's decision. Base is the file's next base when every
// write is made, BaseIfSkipped when the worktree write is skipped; when main
// changed before the first write, the entry is skipped and the base stays.
type syncEntry struct {
	Path          string      `json:"path"`
	Action        string      `json:"action"`
	Role          string      `json:"role"`
	Base          string      `json:"base,omitempty"`
	BaseIfSkipped string      `json:"baseIfSkipped,omitempty"`
	Copy          string      `json:"copy,omitempty"`
	Writes        []syncWrite `json:"writes"`
	Result        string      `json:"result,omitempty"`
}

type syncJournal struct {
	SchemaVersion   int         `json:"schemaVersion"`
	Kind            string      `json:"kind"`
	ID              string      `json:"id"`
	RepositoryID    string      `json:"repositoryId"`
	WorkspaceID     string      `json:"workspaceId"`
	MainWorkspaceID string      `json:"mainWorkspaceId"`
	MainRoot        string      `json:"mainRoot"`
	Root            string      `json:"root"`
	RolesDigest     string      `json:"rolesDigest"`
	Direction       string      `json:"direction"`
	Outcome         string      `json:"outcome,omitempty"`
	StateBefore     Image       `json:"stateBefore"`
	StateAfter      *Image      `json:"stateAfter,omitempty"`
	Entries         []syncEntry `json:"entries"`
}

type syncFile struct {
	exists bool
	data   []byte
	digest string
	mode   fs.FileMode
}

func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validDigest(d string) bool {
	if len(d) != 64 {
		return false
	}
	_, err := hex.DecodeString(d)
	return err == nil && strings.ToLower(d) == d
}

func readSyncFile(d *storage.Dir, p string) (syncFile, error) {
	info, err := d.Lstat(p)
	if os.IsNotExist(err) {
		return syncFile{}, nil
	}
	if err != nil {
		return syncFile{}, err
	}
	if !info.Mode().IsRegular() {
		return syncFile{}, fmt.Errorf("%w: %q is not a regular file", storage.ErrConflict, p)
	}
	data, err := d.ReadFile(p, syncLimit)
	if err != nil {
		return syncFile{}, err
	}
	return syncFile{exists: true, data: data, digest: digestBytes(data), mode: info.Mode().Perm()}, nil
}

// fileDigest is the SHA-256 of the regular file at p, or "" when there is no
// file; another kind of file is an error.
func fileDigest(d *storage.Dir, p string) (string, error) {
	f, err := readSyncFile(d, p)
	return f.digest, err
}

// conflictLabel turns the worktree folder's name into a conflict copy label.
func conflictLabel(root, workspaceID string) string {
	var b strings.Builder
	for _, c := range filepath.Base(root) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	label := strings.Trim(b.String(), "-")
	if label == "" || len(label) > 64 {
		label = workspaceID[:8]
	}
	return label
}

func carried(name string) bool {
	return !strings.Contains(name, ConflictMarker) && !storage.IsTempName(name) && !strings.HasPrefix(name, ".gitlocal-tmp-")
}

// listRole adds the regular files under role e that selected accepts.
func listRole(ctx context.Context, d *storage.Dir, e roles.Entry, selected func(string) bool, out map[string]bool) error {
	var walk func(p string) error
	walk = func(p string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := d.ReadDir(p)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child := path.Join(p, entry.Name())
			switch {
			case entry.IsDir():
				if err = walk(child); err != nil {
					return err
				}
			case entry.Type().IsRegular() && carried(entry.Name()) && selected(child):
				out[child] = true
			}
		}
		return nil
	}
	info, err := d.Lstat(e.Path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.Kind == "file" {
		if info.Mode().IsRegular() && selected(e.Path) {
			out[e.Path] = true
		}
		return nil
	}
	if !info.IsDir() {
		return nil
	}
	return walk(e.Path)
}

func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// syncSetup is what a sync reads under the lock before planning.
type syncSetup struct {
	mainID, mainRoot string
	mainState, state selection.State
	mirrored         []roles.Entry
	rolesDigest      string
	main, wt         *storage.Dir
}

func (s *session) syncSetup(ctx context.Context) (*syncSetup, error) {
	if cleanRoot(s.w.Admin) == cleanRoot(s.w.Common) {
		return nil, fmt.Errorf("%w: run git local sync in a linked worktree; the main checkout holds the canonical copy", storage.ErrConflict)
	}
	main, record, ok := s.mainSource(ctx)
	if !ok {
		return nil, fmt.Errorf("%w: sync needs the main checkout's workspace; run git local init in the main checkout (a bare repository has none)", storage.ErrConflict)
	}
	mainState, err := main.state()
	if err != nil {
		return nil, err
	}
	var current Source
	for _, src := range s.sources {
		if src.ID == s.w.WorkspaceID {
			current = src
		}
	}
	state, err := current.state()
	if err != nil {
		return nil, err
	}
	im, err := readImage(s.meta, roles.File)
	if err != nil {
		return nil, err
	}
	set, err := decodeRoles(im)
	if err != nil {
		return nil, err
	}
	setup := &syncSetup{mainID: main.ID, mainRoot: record.Root, mainState: mainState, state: state, mirrored: set.Paths(roles.Mirrored), rolesDigest: im.Digest}
	var policy secureblob.Policy
	if err = s.meta.ReadJSON("encryption.json", &policy); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range setup.mirrored {
		if !mainState.Selected(e.Path) {
			return nil, fmt.Errorf("%w: mirrored path %q is not selected in the main checkout; track it there or clear its role", storage.ErrConflict, e.Path)
		}
		if !state.Selected(e.Path) {
			return nil, fmt.Errorf("%w: mirrored path %q is not selected in this worktree; run git local track %s here first", storage.ErrConflict, e.Path, e.Path)
		}
		for _, rule := range policy.Sensitive {
			if overlaps(rule.Path, e.Path) {
				return nil, fmt.Errorf("%w: mirrored path %q has encrypted files (%q); sync doesn't carry encrypted files yet", storage.ErrConflict, e.Path, rule.Path)
			}
		}
	}
	return setup, nil
}

func (s *session) readSyncState() (Image, syncState, error) {
	im, err := readImage(s.meta, syncStatePath(s.w.WorkspaceID))
	if err != nil {
		return im, syncState{}, err
	}
	state, err := decodeSyncState(im)
	return im, state, err
}

func decodeSyncState(im Image) (syncState, error) {
	state := syncState{SchemaVersion: 1, Bases: map[string]string{}}
	if !im.Exists {
		return state, nil
	}
	d := json.NewDecoder(bytes.NewReader(im.Data))
	d.DisallowUnknownFields()
	if err := d.Decode(&state); err != nil || state.SchemaVersion != 1 || state.Bases == nil {
		return state, errors.New("invalid sync state")
	}
	for p, digest := range state.Bases {
		if storage.ValidateSelectionPath(p) != nil || !validDigest(digest) {
			return state, errors.New("invalid sync state")
		}
	}
	return state, nil
}

func encodeSyncState(state syncState) (Image, error) {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return Image{}, err
	}
	return image(append(data, '\n'), true, 0600), nil
}

func (s *session) readObject(digest string) ([]byte, error) {
	data, err := s.meta.ReadFile(syncObjectPath(s.w.WorkspaceID, digest), syncLimit)
	if err != nil {
		return nil, err
	}
	if digestBytes(data) != digest {
		return nil, fmt.Errorf("%w: sync object %s is damaged", storage.ErrConflict, digest)
	}
	return data, nil
}

func (s *session) writeObject(data []byte) (string, error) {
	digest := digestBytes(data)
	name := syncObjectPath(s.w.WorkspaceID, digest)
	if _, err := s.meta.Lstat(name); err == nil {
		if _, err = s.readObject(digest); err == nil {
			return digest, nil
		}
	}
	if err := s.meta.MkdirAll(syncObjectsPath(s.w.WorkspaceID)); err != nil {
		return "", err
	}
	return digest, s.meta.AtomicWrite(name, data, 0600)
}

// Sync merges the mirrored paths of the worktree that holds cwd with the main
// checkout. A dry run plans without writing.
func Sync(ctx context.Context, r *gitexec.Runner, cwd string, opts SyncOptions) (SyncResult, error) {
	return syncRun(ctx, r, cwd, opts, nil)
}

func syncRun(ctx context.Context, r *gitexec.Runner, cwd string, opts SyncOptions, f fault) (SyncResult, error) {
	s, err := open(ctx, r, cwd)
	if err != nil {
		return SyncResult{}, err
	}
	defer s.close()
	result := SyncResult{WorkspaceID: s.w.WorkspaceID}
	summarize(&result, nil, false) // empty lists, never null in JSON
	pending, err := s.pending()
	if err != nil {
		return result, err
	}
	if len(pending) > 0 {
		return result, s.pendingError(pending[0])
	}
	setup, err := s.syncSetup(ctx)
	if err != nil {
		return result, err
	}
	result.MainRoot = setup.mainRoot
	if setup.main, err = storage.OpenDir(setup.mainRoot); err != nil {
		return result, err
	}
	defer setup.main.Close()
	if setup.wt, err = storage.OpenDir(s.w.Root); err != nil {
		return result, err
	}
	defer setup.wt.Close()
	stateImage, state, err := s.readSyncState()
	if err != nil {
		return result, err
	}
	bases := map[string][]byte{}
	if !stateImage.Exists {
		for p, data := range opts.SeedBases {
			bases[p] = data
			state.Bases[p] = digestBytes(data)
		}
	}
	base := func(p string) (syncFile, error) {
		digest, ok := state.Bases[p]
		if !ok {
			return syncFile{}, nil
		}
		data, ok := bases[p]
		if !ok {
			var e error
			if data, e = s.readObject(digest); e != nil {
				return syncFile{}, e
			}
		}
		return syncFile{exists: true, data: data, digest: digest}, nil
	}
	mainFiles, wtFiles := map[string]bool{}, map[string]bool{}
	for _, e := range setup.mirrored {
		if err = listRole(ctx, setup.main, e, setup.mainState.Selected, mainFiles); err != nil {
			return result, err
		}
		if err = listRole(ctx, setup.wt, e, setup.state.Selected, wtFiles); err != nil {
			return result, err
		}
	}
	all := map[string]bool{}
	for _, m := range []map[string]bool{mainFiles, wtFiles} {
		for p := range m {
			all[p] = true
		}
	}
	for p := range state.Bases {
		all[p] = true
	}
	paths := make([]string, 0, len(all))
	for p := range all {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	label := conflictLabel(s.w.Root, s.w.WorkspaceID)
	taken := map[string]bool{}
	next := syncState{SchemaVersion: 1, Bases: map[string]string{}}
	objects := map[string][]byte{}
	entries := []syncEntry{}
	for _, p := range paths {
		role, ok := roles.Set{Roles: setup.mirrored}.Lookup(p)
		if !ok || !setup.mainState.Selected(p) || !setup.state.Selected(p) {
			continue // the base of a path that is no longer mirrored is dropped
		}
		B, err := base(p)
		if err != nil {
			return result, err
		}
		M, W := syncFile{}, syncFile{}
		if mainFiles[p] {
			if M, err = readSyncFile(setup.main, p); err != nil {
				return result, err
			}
		}
		if wtFiles[p] {
			if W, err = readSyncFile(setup.wt, p); err != nil {
				return result, err
			}
		}
		entry, err := s.decide(ctx, p, B, M, W, opts.Inbound, label, setup, taken, objects)
		if err != nil {
			return result, err
		}
		entry.Role = role.Path
		if B.exists {
			next.Bases[p] = B.digest
			// A base from the seed snapshot has no object yet, even when the
			// path needs nothing.
			if entry.Action != "" || !stateImage.Exists {
				objects[B.digest] = B.data
			}
		}
		if entry.Action == "" {
			continue
		}
		entries = append(entries, entry)
	}
	for i := range entries {
		e := &entries[i]
		if len(e.Writes) == 0 {
			e.Result = "done"
		}
	}
	if opts.DryRun {
		summarize(&result, entries, true)
		return result, nil
	}
	finalState := func(entries []syncEntry) syncState {
		out := syncState{SchemaVersion: 1, Bases: map[string]string{}}
		for p, d := range next.Bases {
			out.Bases[p] = d
		}
		for _, e := range entries {
			b := e.Base
			switch e.Result {
			case "skipped":
				continue
			case "worktree-skipped":
				b = e.BaseIfSkipped
			}
			if b == "" {
				delete(out.Bases, e.Path)
			} else {
				out.Bases[e.Path] = b
			}
		}
		return out
	}
	planned, err := encodeSyncState(finalState(entries))
	if err != nil {
		return result, err
	}
	if len(entries) == 0 && same(planned, stateImage) {
		return result, nil
	}
	for _, data := range objects {
		if _, err = s.writeObject(data); err != nil {
			return result, err
		}
	}
	id, err := storage.UUID()
	if err != nil {
		return result, err
	}
	j := syncJournal{SchemaVersion: 1, Kind: "sync", ID: id, RepositoryID: s.w.RepositoryID, WorkspaceID: s.w.WorkspaceID, MainWorkspaceID: setup.mainID, MainRoot: setup.mainRoot, Root: s.w.Root, RolesDigest: setup.rolesDigest, Direction: "apply", StateBefore: stateImage, Entries: entries}
	if err = validateSyncJournal(j, s.w.RepositoryID, id); err != nil {
		return result, err
	}
	result.TransactionID = id
	if err = point(ctx, f, "before-journal"); err != nil {
		return result, err
	}
	if err = s.writeSync(j); err != nil {
		return result, err
	}
	if err = point(ctx, f, "journal"); err != nil {
		return result, withRecovery(id, err)
	}
	if err = s.applySync(ctx, &j, setup, f, finalState); err != nil {
		return result, withRecovery(id, err)
	}
	summarize(&result, j.Entries, false)
	return result, nil
}

// decide applies the three-way rule to one file. B is the base, M main's file
// and W the worktree's.
func (s *session) decide(ctx context.Context, p string, B, M, W syncFile, inbound bool, label string, setup *syncSetup, taken map[string]bool, objects map[string][]byte) (syncEntry, error) {
	entry := syncEntry{Path: p}
	eq := func(a, b syncFile) bool { return a.exists == b.exists && a.digest == b.digest }
	keep := func(f syncFile) string {
		if !f.exists {
			return ""
		}
		objects[f.digest] = f.data
		return f.digest
	}
	mode := func(f, fallback syncFile) uint32 {
		if f.exists {
			return uint32(f.mode)
		}
		if fallback.exists {
			return uint32(fallback.mode)
		}
		return 0600
	}
	toWorktree := func(after syncFile, m uint32) {
		entry.Writes = append(entry.Writes, syncWrite{Side: "worktree", Path: p, Before: keep(W), After: keep(after), Mode: m, CAS: true})
	}
	toMain := func(after syncFile, m uint32) {
		entry.Writes = append(entry.Writes, syncWrite{Side: "main", Path: p, Before: keep(M), After: keep(after), Mode: m})
	}
	conflict := func() error {
		entry.Action = "conflict"
		if W.exists {
			for n := 1; ; n++ {
				name := p + ConflictMarker + label + "-" + strconv.Itoa(n)
				if taken[name] {
					continue
				}
				used := false
				for _, d := range []*storage.Dir{setup.main, setup.wt} {
					if _, e := d.Lstat(name); e == nil {
						used = true
					} else if !os.IsNotExist(e) {
						return e
					}
				}
				if used {
					continue
				}
				if storage.ValidateSelectionPath(name) != nil {
					return fmt.Errorf("%w: no valid conflict copy name for %q", storage.ErrConflict, p)
				}
				taken[name] = true
				entry.Copy = name
				break
			}
			for _, side := range []string{"main", "worktree"} {
				entry.Writes = append(entry.Writes, syncWrite{Side: side, Path: entry.Copy, After: keep(W), Mode: uint32(W.mode)})
			}
		}
		entry.Base, entry.BaseIfSkipped = keep(W), keep(W)
		if inbound && !eq(M, W) {
			toWorktree(M, mode(M, W))
			entry.Base = keep(M)
		}
		return nil
	}
	switch {
	case eq(W, B) && eq(M, B):
		return entry, nil
	case eq(M, W):
		if !eq(B, M) {
			entry.Action, entry.Base = "rebase", keep(M)
		}
		return entry, nil
	case eq(W, B): // only main changed
		if !inbound {
			return entry, nil
		}
		entry.Action, entry.Base, entry.BaseIfSkipped = "inbound", keep(M), keep(B)
		toWorktree(M, mode(M, W))
		return entry, nil
	case eq(M, B): // only the worktree changed: edit, add or delete
		entry.Action, entry.Base = "outbound", keep(W)
		toMain(W, mode(W, M))
		entry.BaseIfSkipped = entry.Base
		return entry, nil
	case !B.exists || !M.exists || !W.exists:
		return entry, conflict()
	}
	if bytes.IndexByte(B.data, 0) >= 0 || bytes.IndexByte(M.data, 0) >= 0 || bytes.IndexByte(W.data, 0) >= 0 {
		return entry, conflict()
	}
	merged, clean, err := textmerge.Merge3(ctx, s.r, W.data, B.data, M.data)
	if err != nil {
		return entry, err
	}
	if !clean {
		return entry, conflict()
	}
	result := syncFile{exists: true, data: merged, digest: digestBytes(merged), mode: M.mode}
	entry.Action = "merge"
	if !eq(result, M) {
		toMain(result, uint32(M.mode))
	}
	entry.Base, entry.BaseIfSkipped = keep(W), keep(W)
	if inbound && !eq(result, W) {
		toWorktree(result, uint32(W.mode))
		entry.Base = keep(result)
	} else if eq(result, W) {
		entry.Base = keep(result)
	}
	return entry, nil
}

func summarize(result *SyncResult, entries []syncEntry, planned bool) {
	result.Outbound, result.Inbound, result.Merged, result.Conflicts, result.Skipped = []string{}, []string{}, []string{}, []SyncConflict{}, []string{}
	mainPaths, wtPaths := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		if e.Result == "skipped" {
			result.Skipped = append(result.Skipped, e.Path)
			continue
		}
		switch e.Action {
		case "outbound":
			result.Outbound = append(result.Outbound, e.Path)
		case "inbound":
			if e.Result == "worktree-skipped" {
				result.Skipped = append(result.Skipped, e.Path)
				continue
			}
			result.Inbound = append(result.Inbound, e.Path)
		case "merge":
			result.Merged = append(result.Merged, e.Path)
		case "conflict":
			result.Conflicts = append(result.Conflicts, SyncConflict{Path: e.Path, Copy: e.Copy})
		}
		for _, w := range e.Writes {
			if !planned && w.CAS && e.Result == "worktree-skipped" {
				continue
			}
			if w.Side == "main" {
				mainPaths[e.Role] = true
			} else {
				wtPaths[e.Role] = true
			}
		}
	}
	for _, item := range []struct {
		set map[string]bool
		out *[]string
	}{{mainPaths, &result.MainPaths}, {wtPaths, &result.WorktreePaths}} {
		for p := range item.set {
			*item.out = append(*item.out, p)
		}
		sort.Strings(*item.out)
	}
}

func (s *session) writeSync(j syncJournal) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	if err = s.meta.MkdirAll("transactions"); err != nil {
		return err
	}
	return s.meta.AtomicWrite(syncPath(j.ID), append(data, '\n'), 0600)
}

func (s *session) sideDir(setup *syncSetup, side string) *storage.Dir {
	if side == "main" {
		return setup.main
	}
	return setup.wt
}

// put makes one write: it creates missing parent folders, writes the object
// atomically, or removes the file.
func (s *session) put(d *storage.Dir, w syncWrite) error {
	if w.After == "" {
		err := d.Remove(w.Path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	data, err := s.readObject(w.After)
	if err != nil {
		return err
	}
	if dir := path.Dir(w.Path); dir != "." {
		if err = d.MkdirAll(dir); err != nil {
			return err
		}
	}
	return d.AtomicWrite(w.Path, data, fs.FileMode(w.Mode))
}

func (s *session) recognizeSync(j syncJournal) error {
	im, err := readImage(s.meta, roles.File)
	if err != nil {
		return err
	}
	if im.Digest != j.RolesDigest {
		return fmt.Errorf("%w: roles changed since the sync started", storage.ErrConflict)
	}
	now, err := readImage(s.meta, syncStatePath(j.WorkspaceID))
	if err != nil {
		return err
	}
	if !same(now, j.StateBefore) && (j.StateAfter == nil || !same(now, *j.StateAfter)) {
		return fmt.Errorf("%w: sync state was externally edited", storage.ErrConflict)
	}
	return nil
}

func (s *session) applySync(ctx context.Context, j *syncJournal, setup *syncSetup, f fault, finalState func([]syncEntry) syncState) error {
	if j.Direction != "apply" {
		return errors.New("rollback has started; use --rollback to finish it")
	}
	if j.Outcome == "committed" {
		return s.archiveSync(ctx, *j, f)
	}
	if j.Outcome != "" {
		return errors.New("transaction was rolled back")
	}
	if err := s.recognizeSync(*j); err != nil {
		return err
	}
	for i := range j.Entries {
		e := &j.Entries[i]
		if e.Result != "" {
			continue
		}
		if err := point(ctx, f, "before-entry"); err != nil {
			return err
		}
		result := "done"
		for k, w := range e.Writes {
			d := s.sideDir(setup, w.Side)
			now, err := fileDigest(d, w.Path)
			if err != nil {
				return err
			}
			if now == w.After {
				continue
			}
			if now != w.Before {
				switch {
				case w.CAS:
					result = "worktree-skipped"
					continue
				case k == 0 && w.Side == "main":
					// main changed after planning: leave the file to the next sync
					result = "skipped"
				default:
					return fmt.Errorf("%w: %s file %q changed during the sync", storage.ErrConflict, w.Side, w.Path)
				}
				break
			}
			if err = s.put(d, w); err != nil {
				return err
			}
			if err = point(ctx, f, "write"); err != nil {
				return err
			}
		}
		e.Result = result
		if err := s.writeSync(*j); err != nil {
			return err
		}
		if err := point(ctx, f, "entry"); err != nil {
			return err
		}
	}
	after, err := encodeSyncState(finalState(j.Entries))
	if err != nil {
		return err
	}
	j.StateAfter = &after
	if err = s.writeSync(*j); err != nil {
		return err
	}
	if err = point(ctx, f, "before-state"); err != nil {
		return err
	}
	if err = s.meta.AtomicWrite(syncStatePath(j.WorkspaceID), after.Data, os.FileMode(after.Mode)); err != nil {
		return err
	}
	if err = point(ctx, f, "state"); err != nil {
		return err
	}
	j.Outcome = "committed"
	if err = s.writeSync(*j); err != nil {
		return err
	}
	if err = point(ctx, f, "committed"); err != nil {
		return err
	}
	return s.archiveSync(ctx, *j, f)
}

func (s *session) rollbackSync(ctx context.Context, j *syncJournal, setup *syncSetup, f fault) error {
	if j.Outcome == "committed" {
		return errors.New("transaction already committed; use --resume to finish bookkeeping")
	}
	if j.Outcome == "rolledback" {
		return s.archiveSync(ctx, *j, f)
	}
	if err := s.recognizeSync(*j); err != nil {
		return err
	}
	// Check every file before undoing any, so a refusal changes nothing.
	type undo struct {
		d *storage.Dir
		w syncWrite
	}
	undos := []undo{}
	for i := len(j.Entries) - 1; i >= 0; i-- {
		e := j.Entries[i]
		for k := len(e.Writes) - 1; k >= 0; k-- {
			w := e.Writes[k]
			d := s.sideDir(setup, w.Side)
			now, err := fileDigest(d, w.Path)
			if err != nil {
				return err
			}
			switch {
			case now == w.Before:
			case now == w.After:
				undos = append(undos, undo{d, syncWrite{Side: w.Side, Path: w.Path, Before: w.After, After: w.Before, Mode: w.Mode}})
			case w.CAS || e.Result == "skipped":
				// a skipped write's file belongs to its writer
			default:
				return fmt.Errorf("%w: %s file %q changed since the sync wrote it", storage.ErrConflict, w.Side, w.Path)
			}
		}
	}
	j.Direction = "rollback"
	if err := s.writeSync(*j); err != nil {
		return err
	}
	if err := point(ctx, f, "rollback-intent"); err != nil {
		return err
	}
	for _, u := range undos {
		if u.w.After != "" {
			if _, err := s.readObject(u.w.After); err != nil {
				return err
			}
		}
		if err := s.put(u.d, u.w); err != nil {
			return err
		}
	}
	now, err := readImage(s.meta, syncStatePath(j.WorkspaceID))
	if err != nil {
		return err
	}
	if !same(now, j.StateBefore) {
		if j.StateBefore.Exists {
			err = s.meta.AtomicWrite(syncStatePath(j.WorkspaceID), j.StateBefore.Data, os.FileMode(j.StateBefore.Mode))
		} else {
			err = s.meta.Remove(syncStatePath(j.WorkspaceID))
		}
		if err != nil {
			return err
		}
	}
	j.Outcome = "rolledback"
	if err = s.writeSync(*j); err != nil {
		return err
	}
	if err = point(ctx, f, "rolledback"); err != nil {
		return err
	}
	return s.archiveSync(ctx, *j, f)
}

func (s *session) archiveSync(ctx context.Context, j syncJournal, f fault) error {
	if err := point(ctx, f, "before-archive"); err != nil {
		return err
	}
	if err := s.meta.MkdirAll("transactions/completed"); err != nil {
		return err
	}
	if _, err := s.meta.Lstat(syncCompletedPath(j.ID)); err == nil {
		return fmt.Errorf("%w: completed transaction already exists", storage.ErrConflict)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := s.meta.Rename(syncPath(j.ID), syncCompletedPath(j.ID)); err != nil {
		return err
	}
	if err := point(ctx, f, "archived"); err != nil {
		return err
	}
	return s.collectObjects(j.WorkspaceID)
}

// collectObjects removes the sync objects the worktree's state doesn't name.
// It runs only while no sync journal is pending.
func (s *session) collectObjects(workspaceID string) error {
	pending, err := s.pending()
	if err != nil || len(pending) > 0 {
		return err
	}
	_, state, err := s.readSyncState()
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, d := range state.Bases {
		keep[d] = true
	}
	entries, err := s.meta.ReadDir(syncObjectsPath(workspaceID))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !keep[entry.Name()] {
			if err = s.meta.Remove(filepath.Join(syncObjectsPath(workspaceID), entry.Name())); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func validateSyncJournal(j syncJournal, repo, id string) error {
	if j.SchemaVersion != 1 || j.Kind != "sync" || j.ID != id || j.RepositoryID != repo || !storage.ValidUUID(j.WorkspaceID) || !storage.ValidUUID(j.MainWorkspaceID) || j.WorkspaceID == j.MainWorkspaceID || !filepath.IsAbs(j.MainRoot) || !filepath.IsAbs(j.Root) || (j.Direction != "apply" && j.Direction != "rollback") || (j.Outcome != "" && j.Outcome != "committed" && j.Outcome != "rolledback" && j.Outcome != OutcomeAbandoned) {
		return errors.New("invalid sync journal")
	}
	if j.RolesDigest != "" && !validDigest(j.RolesDigest) {
		return errors.New("invalid sync journal roles digest")
	}
	images := []Image{j.StateBefore}
	if j.StateAfter != nil {
		images = append(images, *j.StateAfter)
	}
	for _, im := range images {
		if !same(im, image(im.Data, im.Exists, im.Mode)) || im.Mode > 0777 || !im.Exists && (len(im.Data) > 0 || im.Mode != 0) {
			return errors.New("invalid sync journal image")
		}
		if _, err := decodeSyncState(im); err != nil {
			return err
		}
	}
	optional := func(d string) bool { return d == "" || validDigest(d) }
	last := ""
	for _, e := range j.Entries {
		if e.Path <= last || storage.ValidateSelectionPath(e.Path) != nil || storage.ValidateSelectionPath(e.Role) != nil || !optional(e.Base) || !optional(e.BaseIfSkipped) {
			return errors.New("invalid or unordered sync entry")
		}
		last = e.Path
		switch e.Action {
		case "rebase", "inbound", "outbound", "merge", "conflict":
		default:
			return errors.New("invalid sync entry action")
		}
		switch e.Result {
		case "", "done", "skipped", "worktree-skipped":
		default:
			return errors.New("invalid sync entry result")
		}
		if e.Copy != "" && (storage.ValidateSelectionPath(e.Copy) != nil || !strings.HasPrefix(e.Copy, e.Path+ConflictMarker)) {
			return errors.New("invalid sync conflict copy")
		}
		for _, w := range e.Writes {
			if w.Side != "main" && w.Side != "worktree" || w.Path != e.Path && w.Path != e.Copy || !optional(w.Before) || !optional(w.After) || w.Before == w.After || w.Mode > 0777 || w.CAS && (w.Side != "worktree" || w.Path != e.Path) {
				return errors.New("invalid sync write")
			}
		}
	}
	return nil
}

func (s *session) readSyncJournal(id string) (syncJournal, bool, error) {
	var j syncJournal
	completed := false
	data, err := s.meta.ReadFile(syncPath(id), 64<<20)
	if os.IsNotExist(err) {
		data, err = s.meta.ReadFile(syncCompletedPath(id), 64<<20)
		completed = true
	}
	if err != nil {
		return j, completed, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(&j); err != nil {
		return j, completed, fmt.Errorf("invalid sync journal: %w", err)
	}
	return j, completed, validateSyncJournal(j, s.w.RepositoryID, id)
}

// RecoverSync resumes or rolls back an interrupted sync. It runs from the
// worktree that started it or from any checkout of the repository.
func RecoverSync(ctx context.Context, r *gitexec.Runner, cwd, id string, rollback bool) (SyncResult, error) {
	return recoverSync(ctx, r, cwd, id, rollback, nil)
}

func recoverSync(ctx context.Context, r *gitexec.Runner, cwd, id string, rollback bool, f fault) (SyncResult, error) {
	if !storage.ValidUUID(id) {
		return SyncResult{}, errors.New("invalid transaction ID")
	}
	s, err := open(ctx, r, cwd)
	if err != nil {
		return SyncResult{}, err
	}
	defer s.close()
	pending, err := s.pending()
	if err != nil {
		return SyncResult{}, err
	}
	for _, other := range pending {
		if other != id {
			return SyncResult{}, s.pendingError(other)
		}
	}
	j, completed, err := s.readSyncJournal(id)
	if err != nil {
		return SyncResult{}, err
	}
	result := SyncResult{WorkspaceID: j.WorkspaceID, TransactionID: id, MainRoot: j.MainRoot}
	summarize(&result, nil, false)
	if completed {
		if rollback && j.Outcome == "rolledback" || !rollback && j.Outcome == "committed" {
			summarize(&result, j.Entries, false)
			return result, nil
		}
		return result, errors.New("transaction already completed with a different outcome")
	}
	// The journal's workspace, not the caller's, owns the state and objects.
	w := *s.w
	w.WorkspaceID = j.WorkspaceID
	s.w = &w
	setup := &syncSetup{mainRoot: j.MainRoot}
	if setup.main, err = storage.OpenDir(j.MainRoot); err != nil {
		return result, err
	}
	defer setup.main.Close()
	if setup.wt, err = storage.OpenDir(j.Root); err != nil {
		return result, err
	}
	defer setup.wt.Close()
	if rollback {
		err = s.rollbackSync(ctx, &j, setup, f)
	} else {
		finalState := func(entries []syncEntry) syncState {
			before, _ := decodeSyncState(j.StateBefore)
			out := syncState{SchemaVersion: 1, Bases: map[string]string{}}
			for p, d := range before.Bases {
				out.Bases[p] = d
			}
			for _, e := range entries {
				b := e.Base
				switch e.Result {
				case "skipped":
					continue
				case "worktree-skipped":
					b = e.BaseIfSkipped
				}
				if b == "" {
					delete(out.Bases, e.Path)
				} else {
					out.Bases[e.Path] = b
				}
			}
			return out
		}
		err = s.applySync(ctx, &j, setup, f, finalState)
	}
	if err != nil {
		return result, withRecovery(id, err)
	}
	summarize(&result, j.Entries, false)
	return result, nil
}

// abandonSync gives up a pending sync: files and the sync state stay as they
// are, and the next sync plans again from the recorded bases.
func (s *session) abandonSync(ctx context.Context, id string) error {
	j, _, err := s.readSyncJournal(id)
	if err != nil {
		return err
	}
	j.Outcome = OutcomeAbandoned
	if err = s.writeSync(j); err != nil {
		return err
	}
	w := *s.w
	w.WorkspaceID = j.WorkspaceID
	s.w = &w
	return s.archiveSync(ctx, j, nil)
}

// SyncInfo is what a sync needs before it takes the exclusive lock: whether
// the worktree has sync state yet and, if not, the seed snapshot its first
// bases come from.
type SyncInfo struct {
	WorkspaceID, Root, MainRoot string
	Stateless                   bool
	SeedSource, SeedSnapshot    string
	Mirrored, MainOnly          []roles.Entry
}

// ReadSyncInfo checks that cwd's worktree can sync and returns its SyncInfo,
// under the shared lock.
func ReadSyncInfo(ctx context.Context, r *gitexec.Runner, cwd string) (SyncInfo, error) {
	s, err := openMode(ctx, r, cwd, true)
	if err != nil {
		return SyncInfo{}, err
	}
	defer s.close()
	setup, err := s.syncSetup(ctx)
	if err != nil {
		return SyncInfo{}, err
	}
	set, err := s.readRoles()
	if err != nil {
		return SyncInfo{}, err
	}
	info := SyncInfo{WorkspaceID: s.w.WorkspaceID, Root: s.w.Root, MainRoot: setup.mainRoot, Mirrored: setup.mirrored, MainOnly: set.Paths(roles.MainOnly)}
	im, err := readImage(s.meta, syncStatePath(s.w.WorkspaceID))
	if err != nil {
		return info, err
	}
	info.Stateless = !im.Exists
	info.SeedSource, info.SeedSnapshot, err = s.seededFrom()
	return info, err
}

// seededFrom returns the source workspace and snapshot of the committed seed
// that initialized this workspace, if any.
func (s *session) seededFrom() (string, string, error) {
	entries, err := s.meta.ReadDir("transactions/completed")
	if os.IsNotExist(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "seed-") || !strings.HasSuffix(name, ".json") || !entry.Type().IsRegular() {
			continue
		}
		j, err := readSeed(s.meta, "transactions/completed/"+name)
		if err != nil {
			continue
		}
		if j.WorkspaceID == s.w.WorkspaceID && j.Outcome == "committed" {
			return j.Source, j.Snapshot, nil
		}
	}
	return "", "", nil
}

// ListRoleFiles lists the regular files under e in the folder root, without
// conflict copies and temporary files.
func ListRoleFiles(ctx context.Context, root string, e roles.Entry) ([]string, error) {
	d, err := storage.OpenDir(root)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	found := map[string]bool{}
	if err = listRole(ctx, d, e, func(string) bool { return true }, found); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(found))
	for p := range found {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}
