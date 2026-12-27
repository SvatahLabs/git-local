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
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/secureblob"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/textmerge"
	"github.com/SvatahLabs/git-local/internal/workspace"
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
// read from the seed snapshot; SeedKept holds the seed snapshot's version of
// the files the seed kept because the worktree had its own, which are no
// common base (see decide). Both are used only while the worktree has no sync
// state.
type SyncOptions struct {
	Inbound   bool
	DryRun    bool
	SeedBases map[string][]byte
	SeedKept  map[string][]byte
}

// SyncConflict names a file whose two sides clashed and the copy that holds
// the worktree's version (empty when the worktree deleted the file).
type SyncConflict struct {
	Path string `json:"path"`
	Copy string `json:"copy,omitempty"`
	// Reason is set for a path the sync can't carry at all (a symbolic link,
	// a file on one side and a folder on the other, names differing only in
	// case); nothing is written for it and its base stays.
	Reason string `json:"reason,omitempty"`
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

// syncState holds each path's base. Seeds holds the seed version of a file
// the seed kept (see SyncOptions.SeedKept) until a sync settles it, so a path
// the first sync held still merges against it later.
type syncState struct {
	SchemaVersion int               `json:"schemaVersion"`
	Bases         map[string]string `json:"bases"`
	Seeds         map[string]string `json:"seeds,omitempty"`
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
	SchemaVersion   int    `json:"schemaVersion"`
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	RepositoryID    string `json:"repositoryId"`
	WorkspaceID     string `json:"workspaceId"`
	MainWorkspaceID string `json:"mainWorkspaceId"`
	MainRoot        string `json:"mainRoot"`
	Root            string `json:"root"`
	RolesDigest     string `json:"rolesDigest"`
	Direction       string `json:"direction"`
	Outcome         string `json:"outcome,omitempty"`
	StateBefore     Image  `json:"stateBefore"`
	StateAfter      *Image `json:"stateAfter,omitempty"`
	// Planned is the base of every path before the entries apply, so a
	// resumed sync keeps the bases of paths without an entry (the seed's on a
	// first sync).
	Planned map[string]string `json:"plannedBases"`
	// PlannedSeeds is the seed version of every kept file not yet settled
	// before the entries apply (see syncState.Seeds).
	PlannedSeeds map[string]string `json:"plannedSeeds,omitempty"`
	Entries      []syncEntry       `json:"entries"`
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

// errSyncTooLarge is readSyncFile's error for a file over syncLimit; sync
// reports such a path as a conflict of its own and carries the rest.
var errSyncTooLarge = fmt.Errorf("larger than the %d MiB sync limit", syncLimit>>20)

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
	if info.Size() > syncLimit {
		return syncFile{}, errSyncTooLarge
	}
	data, err := d.ReadFile(p, syncLimit)
	if err != nil {
		return syncFile{}, err
	}
	return syncFile{exists: true, data: data, digest: digestBytes(data), mode: info.Mode().Perm()}, nil
}

// fileDigest is the SHA-256 of the regular file at p, or "" when there is no
// file; another kind of file is an error. A file over the sync limit, which
// sync never wrote, has the digest digestTooLarge, which matches no write.
func fileDigest(d *storage.Dir, p string) (string, error) {
	f, err := readSyncFile(d, p)
	if errors.Is(err, errSyncTooLarge) {
		return digestTooLarge, nil
	}
	return f.digest, err
}

const digestTooLarge = "too-large"

// labelStem is the worktree folder's name as a conflict copy label: letters,
// digits, '_' and '-', any other character as '-', trimmed of '-'. It may be
// empty or longer than a label may be.
func labelStem(root string) string {
	var b strings.Builder
	for _, c := range filepath.Base(root) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// labelClashStem shortens a stem so that "-<8 hex digits>" still fits.
func labelClashStem(stem string) string {
	if len(stem) > 55 {
		stem = strings.TrimRight(stem[:55], "-")
	}
	return stem
}

// conflictLabel turns the worktree folder's name into a conflict copy label.
// When another worktree (others: the other linked worktrees' roots) has a
// folder of the same name, the workspace ID's first 8 digits are added, so
// neither receives the other's copies.
func conflictLabel(root, workspaceID string, others []string) string {
	label := labelStem(root)
	if label == "" || len(label) > 64 {
		return workspaceID[:8]
	}
	for _, other := range others {
		if labelStem(other) == label {
			return labelClashStem(label) + "-" + workspaceID[:8]
		}
	}
	return label
}

var hexLabel = regexp.MustCompile(`^(?:(.+)-)?[0-9a-f]{8}$`)

// knownLabel reports whether label is one some worktree (roots: every linked
// worktree's root) may give its conflict copies.
func knownLabel(label string, roots []string) bool {
	m := hexLabel.FindStringSubmatch(label)
	if m != nil && m[1] == "" {
		return true
	}
	for _, root := range roots {
		stem := labelStem(root)
		if stem == label || m != nil && m[1] == labelClashStem(stem) {
			return true
		}
	}
	return false
}

// copyLabel is the label in the name of conflict copy p.
func copyLabel(p string) string {
	rest := p[strings.LastIndex(p, ConflictMarker)+len(ConflictMarker):]
	return rest[:strings.LastIndex(rest, "-")]
}

// conflictCopy matches the names sync gives conflict copies:
// <file>.conflict-<label>-<n>, the label as conflictLabel makes it.
var conflictCopy = regexp.MustCompile(`\.conflict-[A-Za-z0-9_-]{1,64}-[1-9][0-9]*$`)

func carried(name string) bool {
	return !conflictCopy.MatchString(name) && !storage.IsTempName(name) && !strings.HasPrefix(name, ".gitlocal-tmp-")
}

// listRole adds the regular files under role e that selected accepts to out,
// to odd every other entry that isn't a folder (a symbolic link, a special
// file) and a role root of the wrong kind, and to copies the conflict copies;
// odd and copies may be nil. A folder that is a repository or a worktree is
// odd as a whole: its files, .git included, belong to that repository.
func listRole(ctx context.Context, d *storage.Dir, e roles.Entry, selected func(string) bool, out, odd, copies map[string]bool) error {
	mark := func(p string) {
		if odd != nil && selected(p) {
			odd[p] = true
		}
	}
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
		if selection.HasGitMetadata(entries) {
			mark(p)
			return nil
		}
		for _, entry := range entries {
			child := path.Join(p, entry.Name())
			switch {
			case entry.IsDir():
				if err = walk(child); err != nil {
					return err
				}
			case !carried(entry.Name()):
				if copies != nil && entry.Type().IsRegular() && conflictCopy.MatchString(entry.Name()) && selected(child) {
					copies[child] = true
				}
			case entry.Type().IsRegular():
				if selected(child) {
					out[child] = true
				}
			default:
				mark(child)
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
		} else {
			mark(e.Path)
		}
		return nil
	}
	if !info.IsDir() {
		mark(e.Path)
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
	for _, m := range []map[string]string{state.Bases, state.Seeds} {
		for p, digest := range m {
			if storage.ValidateSelectionPath(p) != nil || !validDigest(digest) {
				return state, errors.New("invalid sync state")
			}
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
	mainOdd, wtOdd, mainCopies, wtCopies := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range setup.mirrored {
		if err = listRole(ctx, setup.main, e, setup.mainState.Selected, mainFiles, mainOdd, mainCopies); err != nil {
			return result, err
		}
		if err = listRole(ctx, setup.wt, e, setup.state.Selected, wtFiles, wtOdd, wtCopies); err != nil {
			return result, err
		}
	}
	all := map[string]bool{}
	for _, m := range []map[string]bool{mainFiles, wtFiles, mainOdd, wtOdd} {
		for p := range m {
			all[p] = true
		}
	}
	// A path with only a seed version is visited too, so it is held while a
	// symbolic link hides it and its seed version is kept.
	for _, m := range []map[string]string{state.Bases, state.Seeds} {
		for p := range m {
			all[p] = true
		}
	}
	paths := make([]string, 0, len(all))
	for p := range all {
		// the base of a path that is no longer mirrored is dropped
		if _, ok := (roles.Set{Roles: setup.mirrored}).Lookup(p); ok && setup.mainState.Selected(p) && setup.state.Selected(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	blocked, err := s.blockedPaths(setup, paths, mainFiles, wtFiles, mainOdd, wtOdd)
	if err != nil {
		return result, err
	}
	stuck := []SyncConflict{}
	report := func(entries []syncEntry, planned bool) {
		summarize(&result, entries, planned)
		result.Conflicts = append(result.Conflicts, stuck...)
		sort.SliceStable(result.Conflicts, func(i, j int) bool { return result.Conflicts[i].Path < result.Conflicts[j].Path })
	}
	registered, err := workspace.RegisteredRoots(ctx, s.r, s.w)
	if err != nil {
		return result, err
	}
	linkedRoots, others := []string{}, []string{}
	for _, root := range registered {
		if cleanRoot(root) == cleanRoot(setup.mainRoot) {
			continue
		}
		linkedRoots = append(linkedRoots, root)
		if cleanRoot(root) != cleanRoot(s.w.Root) {
			others = append(others, root)
		}
	}
	label := conflictLabel(s.w.Root, s.w.WorkspaceID, others)
	// A file named like a conflict copy is never carried. One whose label no
	// worktree uses is likely a user's file (or an old copy), so it is
	// reported rather than skipped without a word.
	odd := map[string]bool{}
	for _, m := range []map[string]bool{mainCopies, wtCopies} {
		for p := range m {
			if !odd[p] && !knownLabel(copyLabel(p), linkedRoots) {
				odd[p] = true
				stuck = append(stuck, SyncConflict{Path: p, Reason: "named like a conflict copy (" + ConflictMarker + "<label>-<n>) that no worktree's label matches, so sync never carries it; rename it to have it carried, or delete it if it is an old copy"})
			}
		}
	}
	taken := map[string]bool{}
	next := syncState{SchemaVersion: 1, Bases: map[string]string{}, Seeds: map[string]string{}}
	objects := map[string][]byte{}
	entries := []syncEntry{}
	for _, p := range paths {
		role, _ := roles.Set{Roles: setup.mirrored}.Lookup(p)
		B, err := base(p)
		if err != nil {
			return result, err
		}
		// The seed version of a kept file: from the seed on the first sync,
		// from the state while no sync has settled the file.
		S := syncFile{}
		if !B.exists {
			if data, ok := opts.SeedKept[p]; ok && !stateImage.Exists {
				S = syncFile{exists: true, data: data, digest: digestBytes(data)}
			} else if digest, ok := state.Seeds[p]; ok && stateImage.Exists {
				if data, err = s.readObject(digest); err != nil {
					return result, err
				}
				S = syncFile{exists: true, data: data, digest: digest}
			}
			if S.exists {
				next.Seeds[p] = S.digest
				objects[S.digest] = S.data
			}
		}
		hold := func(why string) {
			// Nothing is written for it; its base (or seed version) stays for
			// when it can sync.
			if B.exists {
				next.Bases[p] = B.digest
				if !stateImage.Exists {
					objects[B.digest] = B.data
				}
			}
			stuck = append(stuck, SyncConflict{Path: p, Reason: why})
		}
		if why, ok := blocked[p]; ok {
			hold(why)
			continue
		}
		M, W := syncFile{}, syncFile{}
		tooLarge := ""
		for _, side := range []struct {
			name   string
			listed bool
			d      *storage.Dir
			f      *syncFile
		}{{"main checkout", mainFiles[p], setup.main, &M}, {"worktree", wtFiles[p], setup.wt, &W}} {
			if !side.listed {
				continue
			}
			f, err := readSyncFile(side.d, p)
			if errors.Is(err, errSyncTooLarge) {
				tooLarge = fmt.Sprintf("the file in the %s is %v", side.name, err)
				continue
			}
			if err != nil {
				return result, err
			}
			*side.f = f
		}
		if tooLarge != "" {
			hold(tooLarge)
			continue
		}
		if !B.exists && !M.exists && !W.exists {
			// gone from both sides, and not hidden: nothing is left to settle
			delete(next.Seeds, p)
		}
		entry, err := s.decide(ctx, p, B, M, W, S, opts.Inbound, label, setup, taken, objects)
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
	if opts.Inbound {
		// A conflict under --outbound-only put this worktree's copy in main
		// only; a full sync brings it here.
		copies, held, err := s.owedCopies(setup, label, mainCopies, wtOdd, objects)
		if err != nil {
			return result, err
		}
		stuck = append(stuck, held...)
		if len(copies) > 0 {
			entries = append(entries, copies...)
			sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
		}
	}
	for i := range entries {
		e := &entries[i]
		if len(e.Writes) == 0 {
			e.Result = "done"
		}
	}
	if opts.DryRun {
		report(entries, true)
		return result, nil
	}
	finalState := func(entries []syncEntry) syncState { return finalBases(next.Bases, next.Seeds, entries) }
	planned, err := encodeSyncState(finalState(entries))
	if err != nil {
		return result, err
	}
	if len(entries) == 0 && same(planned, stateImage) {
		report(nil, false)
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
	j := syncJournal{SchemaVersion: 1, Kind: "sync", ID: id, RepositoryID: s.w.RepositoryID, WorkspaceID: s.w.WorkspaceID, MainWorkspaceID: setup.mainID, MainRoot: setup.mainRoot, Root: s.w.Root, RolesDigest: setup.rolesDigest, Direction: "apply", StateBefore: stateImage, Planned: next.Bases, PlannedSeeds: next.Seeds, Entries: entries}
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
	report(j.Entries, false)
	return result, nil
}

// finalBases is the state after entries apply to the planned bases. A kept
// file's seed version stays while the file has no base and no sync has
// settled it: it was held or needed nothing, its entry was skipped, or its
// entry wrote nothing.
func finalBases(planned, seeds map[string]string, entries []syncEntry) syncState {
	out := syncState{SchemaVersion: 1, Bases: map[string]string{}}
	for p, d := range planned {
		out.Bases[p] = d
	}
	settled := map[string]bool{}
	for _, e := range entries {
		if e.Result != "skipped" && e.Result != "worktree-skipped" && len(e.Writes) > 0 {
			settled[e.Path] = true
		}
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
	for p, d := range seeds {
		if _, ok := out.Bases[p]; !ok && !settled[p] {
			if out.Seeds == nil {
				out.Seeds = map[string]string{}
			}
			out.Seeds[p] = d
		}
	}
	return out
}

// owedCopies plans writing into the worktree the conflict copies with this
// worktree's label that main has and the worktree doesn't.
func (s *session) owedCopies(setup *syncSetup, label string, mainCopies, wtOdd map[string]bool, objects map[string][]byte) ([]syncEntry, []SyncConflict, error) {
	out, held := []syncEntry{}, []SyncConflict{}
	for p := range mainCopies {
		// <file>.conflict-<label>-<n> with exactly this worktree's label
		i := strings.LastIndex(p, ConflictMarker)
		if i <= 0 {
			continue
		}
		rest := p[i+len(ConflictMarker):]
		role, ok := roles.Set{Roles: setup.mirrored}.Lookup(p)
		if !strings.HasPrefix(rest, label+"-") || strings.Trim(rest[len(label)+1:], "0123456789") != "" || !ok || !setup.state.Selected(p) {
			continue
		}
		odd := false
		for q := path.Dir(p); q != "." && q != "/"; q = path.Dir(q) {
			odd = odd || wtOdd[q]
		}
		if odd {
			continue
		}
		if _, err := setup.wt.Lstat(p); err == nil || errors.Is(err, syscall.ENOTDIR) {
			continue
		} else if !os.IsNotExist(err) {
			return nil, nil, err
		}
		C, err := readSyncFile(setup.main, p)
		if errors.Is(err, errSyncTooLarge) {
			held = append(held, SyncConflict{Path: p, Reason: "this worktree's conflict copy in the main checkout is " + err.Error() + ", so it isn't copied here; it stays in the main checkout"})
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if !C.exists {
			continue
		}
		objects[C.digest] = C.data
		out = append(out, syncEntry{Path: p, Role: role.Path, Action: "copy", Writes: []syncWrite{{Side: "worktree", Path: p, After: C.digest, Mode: uint32(C.mode), CAS: true}}})
	}
	return out, held, nil
}

// oddReason says why sync can't carry q, which listRole found odd.
func oddReason(d *storage.Dir, q, side string) string {
	if info, err := d.Lstat(q); err == nil && info.IsDir() {
		return fmt.Sprintf("%s is a Git repository or worktree in the %s; sync doesn't carry files into or out of it", q, side)
	}
	return fmt.Sprintf("%s is a symbolic link or special file in the %s; sync carries regular files only", q, side)
}

// blockedPaths finds the paths sync can't carry, with the reason: a symbolic
// link, special file or repository at the path or a folder above it, a file in one
// checkout where the other has a folder, and, on a case-insensitive file
// system, names that differ only in case. Applying a write to any of them
// would fail halfway or lose a file.
func (s *session) blockedPaths(setup *syncSetup, paths []string, mainFiles, wtFiles, mainOdd, wtOdd map[string]bool) (map[string]string, error) {
	blocked := map[string]string{}
	current, dirs := map[string]bool{}, map[string]bool{}
	for _, m := range []map[string]bool{mainFiles, wtFiles} {
		for p := range m {
			current[p] = true
			for q := path.Dir(p); q != "." && q != "/"; q = path.Dir(q) {
				dirs[q] = true
			}
		}
	}
	sides := []struct {
		name       string
		d          *storage.Dir
		files, odd map[string]bool
	}{{"main checkout", setup.main, mainFiles, mainOdd}, {"worktree", setup.wt, wtFiles, wtOdd}}
	typeClash := func(q string) string {
		return fmt.Sprintf("%s is a file in one checkout and a folder in the other; make them the same kind", q)
	}
	for _, p := range paths {
		if !current[p] && !mainOdd[p] && !wtOdd[p] {
			// Gone from both listings: only its base is dropped and nothing is
			// written, unless a folder above it is a symbolic link on a side,
			// which hides the file rather than deleting it.
			for q := path.Dir(p); q != "." && q != "/"; q = path.Dir(q) {
				for _, side := range sides {
					if side.odd[q] && blocked[p] == "" {
						blocked[p] = oddReason(side.d, q, side.name)
					}
				}
			}
			continue
		}
		why := ""
		for q := p; why == "" && q != "." && q != "/"; q = path.Dir(q) {
			for _, side := range sides {
				if side.odd[q] {
					why = oddReason(side.d, q, side.name)
					break
				}
			}
			if why == "" && q != p && current[q] {
				why = typeClash(q)
			}
		}
		if why == "" && current[p] && dirs[p] {
			why = typeClash(p)
		}
		for _, side := range sides {
			if why != "" || side.files[p] {
				continue
			}
			info, err := side.d.Lstat(p)
			switch {
			case err == nil && info.IsDir():
				why = typeClash(p)
			case err == nil:
			case errors.Is(err, syscall.ENOTDIR):
				why = fmt.Sprintf("a folder above %s is a file in the %s; make them the same kind", p, side.name)
			case !os.IsNotExist(err):
				return nil, err
			}
		}
		if why != "" {
			blocked[p] = why
		}
	}
	if s.ignoreCase || foldsCase(setup.main, mainFiles) || foldsCase(setup.wt, wtFiles) {
		// Names that differ only in case, of a file or of a folder above it,
		// are one here; carrying them would write one and delete the other,
		// or put a file in the other spelling's folder.
		spellings := map[string]map[string]bool{}
		for p := range current {
			for q := p; q != "." && q != "/"; q = path.Dir(q) {
				key := strings.ToLower(q)
				if spellings[key] == nil {
					spellings[key] = map[string]bool{}
				}
				spellings[key][q] = true
			}
		}
		for p := range current {
			for q := p; q != "." && q != "/" && blocked[p] == ""; q = path.Dir(q) {
				group := spellings[strings.ToLower(q)]
				if len(group) < 2 {
					continue
				}
				g := make([]string, 0, len(group))
				for name := range group {
					g = append(g, name)
				}
				sort.Strings(g)
				blocked[p] = fmt.Sprintf("names differ only in case (%s); rename it the same way in both checkouts", strings.Join(g, ", "))
			}
		}
	}
	return blocked, nil
}

// foldsCase reports whether the file system under d treats names that differ
// only in case as one, probing a file of files whose name has a letter: the
// other case finds it there, and isn't a listed file of its own. With no such
// file it reports false, and core.ignorecase decides.
func foldsCase(d *storage.Dir, files map[string]bool) bool {
	for p := range files {
		base := path.Base(p)
		other := strings.ToUpper(base)
		if other == base {
			other = strings.ToLower(base)
		}
		if other == base {
			continue
		}
		q := path.Join(path.Dir(p), other)
		if files[q] {
			return false
		}
		_, err := d.Lstat(q)
		return err == nil
	}
	return false
}

// decide applies the three-way rule to one file. B is the base, M main's file
// and W the worktree's; S is the seed's version of a file the seed kept.
func (s *session) decide(ctx context.Context, p string, B, M, W, S syncFile, inbound bool, label string, setup *syncSetup, taken map[string]bool, objects map[string][]byte) (syncEntry, error) {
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
			// With --outbound-only nothing here is rewritten: the copy goes
			// to main, and this worktree gets it at its next full sync.
			sides := []string{"main"}
			if inbound {
				sides = append(sides, "worktree")
			}
			for _, side := range sides {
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
	case !B.exists && S.exists && M.exists != W.exists:
		// A file the seed kept, gone from one side since: main deleted it
		// after the seed snapshot that had it, or the worktree deleted its
		// own copy. Either way a deletion meets a change, as with a base.
		return entry, conflict()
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
	case !B.exists && M.exists && W.exists && bytes.IndexByte(M.data, 0) < 0 && bytes.IndexByte(W.data, 0) < 0:
		// Both checkouts have the file and there is no common version (a file
		// the seed kept, or one both added). A kept file merges against the
		// seed's version S, main's own earlier version, when the worktree's
		// just adds lines to it: S then stands for a common version, and
		// main's edits since the seed survive. Otherwise main's file is taken
		// when it just adds lines to the worktree's (nothing of the worktree's
		// is lost), and, without S only, the worktree's is carried when it
		// just adds lines to main's. Anything else could drop lines or bring
		// back lines main deleted, so it is a conflict.
		hasS := S.exists && bytes.IndexByte(S.data, 0) < 0
		switch {
		case hasS && textmerge.PureInserts(S.data, W.data):
			if eq(M, S) { // main unchanged since the seed
				entry.Action, entry.Base = "outbound", keep(W)
				toMain(W, mode(W, M))
				entry.BaseIfSkipped = entry.Base
				return entry, nil
			}
			B = S // merged below
		case !hasS && textmerge.PureInserts(M.data, W.data):
			entry.Action, entry.Base = "outbound", keep(W)
			toMain(W, mode(W, M))
			entry.BaseIfSkipped = entry.Base
			return entry, nil
		case textmerge.PureInserts(W.data, M.data):
			if !inbound {
				return entry, nil
			}
			entry.Action, entry.Base, entry.BaseIfSkipped = "inbound", keep(M), ""
			toWorktree(M, mode(M, W))
			return entry, nil
		default:
			return entry, conflict()
		}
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
		case "inbound", "copy":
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
	// The old state goes back before any file does, so the bases never
	// describe files the rollback already restored.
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
	for _, m := range []map[string]string{state.Bases, state.Seeds} {
		for _, d := range m {
			keep[d] = true
		}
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
	for _, m := range []map[string]string{j.Planned, j.PlannedSeeds} {
		for p, d := range m {
			if storage.ValidateSelectionPath(p) != nil || !validDigest(d) {
				return errors.New("invalid sync journal planned base")
			}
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
		case "copy":
			if e.Copy != "" || e.Base != "" || !conflictCopy.MatchString(e.Path) || len(e.Writes) != 1 || e.Writes[0].Side != "worktree" || e.Writes[0].Before != "" || e.Writes[0].After == "" {
				return errors.New("invalid sync copy entry")
			}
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
		planned := j.Planned
		if planned == nil { // a journal written before plannedBases existed
			before, _ := decodeSyncState(j.StateBefore)
			planned = before.Bases
		}
		finalState := func(entries []syncEntry) syncState { return finalBases(planned, j.PlannedSeeds, entries) }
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
	// SeedCreated holds the files the seed wrote and SeedIdentical those it
	// found identical; the seed snapshot is the base only for these.
	// SeedIdentical is nil for a seed journal from before it was recorded.
	SeedCreated, SeedIdentical map[string]bool
	// SeedUnreadable names a seed journal that couldn't be read when none
	// that could was this worktree's: the seed versions may be missing.
	SeedUnreadable     string
	Mirrored, MainOnly []roles.Entry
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
	info.SeedSource, info.SeedSnapshot, info.SeedCreated, info.SeedIdentical, info.SeedUnreadable, err = s.seededFrom()
	return info, err
}

// seededFrom returns the source workspace and snapshot of the committed seed
// that initialized this workspace, if any, the files it created and the
// files it found identical (nil when the journal predates that record).
func (s *session) seededFrom() (string, string, map[string]bool, map[string]bool, string, error) {
	entries, err := s.meta.ReadDir("transactions/completed")
	if os.IsNotExist(err) {
		return "", "", nil, nil, "", nil
	}
	if err != nil {
		return "", "", nil, nil, "", err
	}
	unreadable := ""
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "seed-") || !strings.HasSuffix(name, ".json") || !entry.Type().IsRegular() {
			continue
		}
		j, err := readSeed(s.meta, "transactions/completed/"+name)
		if err != nil {
			// Only a journal that may be this worktree's counts: one whose
			// list is lost still names its workspace, and a damaged one may
			// still show it.
			var listErr *SeedListError
			mine := j.WorkspaceID == s.w.WorkspaceID && j.Outcome == "committed"
			if !errors.As(err, &listErr) {
				mine = seedJournalMayBe(s.meta, "transactions/completed/"+name, s.w.WorkspaceID)
			}
			if mine && unreadable == "" {
				unreadable = name + ": " + err.Error()
			}
			continue
		}
		if j.WorkspaceID == s.w.WorkspaceID && j.Outcome == "committed" {
			created := map[string]bool{}
			for _, file := range j.Files {
				created[file.Path] = true
			}
			var identical map[string]bool
			if j.Identical != nil {
				identical = map[string]bool{}
				for _, p := range j.Identical {
					identical[p] = true
				}
			}
			return j.Source, j.Snapshot, created, identical, "", nil
		}
	}
	return "", "", nil, nil, unreadable, nil
}

var journalWorkspace = regexp.MustCompile(`"workspaceId"\s*:\s*"([^"]*)"`)

// seedJournalMayBe reports whether the damaged seed journal name may be
// workspace id's: it is, unless what is left of it names another workspace.
func seedJournalMayBe(meta *storage.Dir, name, id string) bool {
	data, err := meta.ReadFile(name, JournalLimit)
	if err != nil {
		return true
	}
	m := journalWorkspace.FindSubmatch(data)
	return m == nil || string(m[1]) == id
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
	if err = listRole(ctx, d, e, func(string) bool { return true }, found, nil, nil); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(found))
	for p := range found {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}
