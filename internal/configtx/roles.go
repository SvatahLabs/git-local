package configtx

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// RoleResult reports a role change. Entry is the recorded role (empty after a
// clear).
type RoleResult struct {
	WorkspaceID, TransactionID string
	Path                       string
	Entry                      roles.Entry
	Changed                    bool
}

// SetRole records role (mirrored or main-only) for the path arg names,
// relative to cwd, through a configuration journal. The path must be selected
// in the main checkout's workspace; its kind comes from that selection or the
// main checkout's file.
func SetRole(ctx context.Context, r *gitexec.Runner, cwd, arg, role string) (RoleResult, error) {
	if !roles.ValidRole(role) {
		return RoleResult{}, fmt.Errorf("role must be %s or %s", roles.Mirrored, roles.MainOnly)
	}
	return changeRole(ctx, r, cwd, arg, role, nil)
}

// ClearRole removes the role of the path arg names; the path becomes
// per-worktree again. Clearing a path without a role changes nothing.
func ClearRole(ctx context.Context, r *gitexec.Runner, cwd, arg string) (RoleResult, error) {
	return changeRole(ctx, r, cwd, arg, "", nil)
}

// ReadRoles returns the repository's roles under the shared lock.
func ReadRoles(ctx context.Context, r *gitexec.Runner, cwd string) (roles.Set, error) {
	s, err := openMode(ctx, r, cwd, true)
	if err != nil {
		return roles.Set{}, err
	}
	defer s.close()
	return s.readRoles()
}

func (s *session) readRoles() (roles.Set, error) {
	im, err := readImage(s.meta, roles.File)
	if err != nil {
		return roles.Set{}, err
	}
	return decodeRoles(im)
}

func decodeRoles(im Image) (roles.Set, error) {
	if !im.Exists {
		return roles.Empty(), nil
	}
	return roles.Decode(im.Data)
}

// mainSource returns the active workspace of the main checkout: the one whose
// identity file is in the common Git directory, with the root Git registers
// for it now, since a repository folder can move after init. A bare
// repository's worktrees have none.
func (s *session) mainSource(ctx context.Context) (Source, workspace.Record, bool) {
	var id workspace.Identity
	if err := s.common.ReadJSON("gitlocal-workspace.json", &id); err == nil && id.RepositoryID == s.w.RepositoryID {
		for _, src := range s.sources {
			if src.ID != id.WorkspaceID {
				continue
			}
			record, err := src.record()
			if err != nil || record.State != "active" {
				break
			}
			if cleanRoot(record.Admin) == cleanRoot(s.w.Common) {
				return src, record, true
			}
			root := s.w.Root
			if cleanRoot(s.w.Admin) != cleanRoot(s.w.Common) {
				roots, e := workspace.RegisteredRoots(ctx, s.r, s.w)
				if e != nil || len(roots) == 0 {
					break
				}
				root = roots[0]
			}
			record.Admin, record.Root = s.w.Common, root
			return src, record, true
		}
	}
	return mainOf(s.sources, s.w.Common)
}

func mainOf(sources []Source, common string) (Source, workspace.Record, bool) {
	common = cleanRoot(common)
	for _, src := range sources {
		record, err := src.record()
		if err == nil && record.State == "active" && cleanRoot(record.Admin) == common {
			return src, record, true
		}
	}
	return Source{}, workspace.Record{}, false
}

// roleKind takes the kind from an exact include rule of the main selection,
// or else from the main checkout's file system.
func roleKind(state selection.State, root, p string) (string, error) {
	for _, rule := range state.Include {
		if rule.Path == p {
			return rule.Kind, nil
		}
	}
	files, err := storage.OpenDir(root)
	if err != nil {
		return "", err
	}
	defer files.Close()
	info, err := files.Lstat(p)
	if err != nil {
		return "", fmt.Errorf("%w: cannot inspect %q in the main checkout: %v", storage.ErrConflict, p, err)
	}
	switch {
	case info.IsDir():
		return "directory", nil
	case info.Mode().IsRegular():
		return "file", nil
	}
	return "", fmt.Errorf("%w: %q in the main checkout is neither a file nor a directory", storage.ErrConflict, p)
}

func changeRole(ctx context.Context, r *gitexec.Runner, cwd, arg, role string, f fault) (RoleResult, error) {
	s, err := open(ctx, r, cwd)
	if err != nil {
		return RoleResult{}, err
	}
	defer s.close()
	pending, err := s.pending()
	if err != nil {
		return RoleResult{}, err
	}
	if len(pending) > 0 {
		return RoleResult{}, s.pendingError(pending[0])
	}
	engine, err := selection.New(r, s.w.Root, s.w.Admin)
	if err != nil {
		return RoleResult{}, err
	}
	p, err := engine.Normalize(cwd, arg)
	engine.Close()
	if err != nil {
		return RoleResult{}, err
	}
	result := RoleResult{WorkspaceID: s.w.WorkspaceID, Path: p}
	before, err := readImage(s.meta, roles.File)
	if err != nil {
		return result, err
	}
	current, err := decodeRoles(before)
	if err != nil {
		return result, err
	}
	var next roles.Set
	operation := "role-clear"
	if role == "" {
		if e, ok := current.Lookup(p); ok && e.Path != p {
			return result, fmt.Errorf("%w: %q has no role of its own; it is inside %q (%s); clear that path instead", storage.ErrConflict, p, e.Path, e.Role)
		}
		next, err = current.With(p, nil)
	} else {
		operation = "role-set"
		main, record, ok := s.mainSource(ctx)
		if !ok {
			return result, fmt.Errorf("%w: roles need the main checkout's workspace; run git local init in the main checkout (a bare repository has none)", storage.ErrConflict)
		}
		state, e := main.state()
		if e != nil {
			return result, e
		}
		if !state.Selected(p) {
			return result, fmt.Errorf("%w: %q is not selected in the main checkout; run git local track %s there first", storage.ErrConflict, p, p)
		}
		kind, e := roleKind(state, record.Root, p)
		if e != nil {
			return result, e
		}
		result.Entry = roles.Entry{Path: p, Kind: kind, Role: role}
		next, err = current.With(p, &result.Entry)
	}
	if err != nil {
		return result, err
	}
	after := image(nil, false, 0)
	if len(next.Roles) > 0 {
		data, e := roles.Encode(next)
		if e != nil {
			return result, e
		}
		mode := before.Mode
		if !before.Exists {
			mode = 0600
		}
		after = image(data, true, mode)
	}
	if same(before, after) {
		return result, nil
	}
	if before.Exists && after.Exists {
		// A valid file in another form (compact, reordered) holding the same
		// roles is not a change.
		if canonical, e := roles.Encode(current); e == nil && bytes.Equal(canonical, after.Data) {
			return result, nil
		}
	}
	ignore, err := readImage(s.common, "info/exclude")
	if err != nil {
		return result, err
	}
	id, err := storage.UUID()
	if err != nil {
		return result, err
	}
	j := Journal{SchemaVersion: 1, Kind: "roles", ID: id, RepositoryID: s.w.RepositoryID, WorkspaceID: s.w.WorkspaceID, Operation: operation, Direction: "apply", Sources: s.sources, Before: before, After: after, ExcludeBefore: ignore, ExcludeUnion: ignore, ExcludeAfter: ignore}
	if _, err = encodeNew(j); err != nil {
		return result, err
	}
	result.TransactionID = j.ID
	if err = point(ctx, f, "before-journal"); err != nil {
		return result, err
	}
	if err = s.meta.MkdirAll("transactions"); err != nil {
		return result, err
	}
	if err = s.writeJournal(j); err != nil {
		return result, err
	}
	if err = point(ctx, f, "journal"); err != nil {
		return result, withRecovery(j.ID, err)
	}
	if err = s.applyRoles(ctx, &j, f); err != nil {
		return result, withRecovery(j.ID, err)
	}
	result.Changed = true
	return result, nil
}

// recognizeRoles checks a roles journal's inputs before each write: no
// workspace registration or selection changed, roles.json holds the recorded
// before or after image, and info/exclude is untouched.
func (s *session) recognizeRoles(j Journal) error {
	actual, err := s.readSources()
	if err != nil {
		return err
	}
	if len(actual) != len(j.Sources) {
		return fmt.Errorf("%w: workspace registrations changed", storage.ErrConflict)
	}
	for i, src := range actual {
		expected := j.Sources[i]
		if src.ID != expected.ID || !same(src.Record, expected.Record) || !same(src.Selection, expected.Selection) {
			return fmt.Errorf("%w: workspace registration or selection changed", storage.ErrConflict)
		}
	}
	now, err := readImage(s.meta, roles.File)
	if err != nil {
		return err
	}
	if !same(now, j.Before) && !same(now, j.After) {
		return fmt.Errorf("%w: %s was externally edited", storage.ErrConflict, roles.File)
	}
	ignore, err := readImage(s.common, "info/exclude")
	if err != nil {
		return err
	}
	if !same(ignore, j.ExcludeBefore) {
		return fmt.Errorf("%w: info/exclude was externally edited; reconcile it with the recorded transaction before recovery", storage.ErrConflict)
	}
	return nil
}

func (s *session) applyRoles(ctx context.Context, j *Journal, f fault) error {
	if j.Direction != "apply" {
		return errors.New("rollback has started; use --rollback to finish it")
	}
	if j.Outcome == "committed" {
		return s.archive(ctx, *j, f)
	}
	if j.Outcome != "" {
		return errors.New("transaction was rolled back")
	}
	if err := s.install(ctx, *j, j.After, true, f, "roles"); err != nil {
		return err
	}
	if err := s.recognize(*j); err != nil {
		return err
	}
	j.Outcome = "committed"
	if err := s.writeJournal(*j); err != nil {
		return err
	}
	if err := point(ctx, f, "committed"); err != nil {
		return err
	}
	return s.archive(ctx, *j, f)
}

func validateRolesJournal(j Journal, repo, id string) error {
	if j.SchemaVersion != 1 || j.ID != id || j.RepositoryID != repo || !storage.ValidUUID(j.WorkspaceID) || (j.Operation != "role-set" && j.Operation != "role-clear") || (j.Direction != "apply" && j.Direction != "rollback") || (j.Outcome != "" && j.Outcome != "committed" && j.Outcome != "rolledback" && j.Outcome != OutcomeAbandoned) {
		return errors.New("invalid roles journal")
	}
	for _, im := range []Image{j.Before, j.After, j.ExcludeBefore, j.ExcludeUnion, j.ExcludeAfter} {
		if !same(im, image(im.Data, im.Exists, im.Mode)) || im.Mode > 0777 || !im.Exists && (len(im.Data) > 0 || im.Mode != 0) {
			return errors.New("invalid roles journal image")
		}
	}
	if !same(j.ExcludeBefore, j.ExcludeUnion) || !same(j.ExcludeBefore, j.ExcludeAfter) {
		return errors.New("roles journal changes info/exclude")
	}
	// Before is the file as it was, which may be valid in another form; After
	// is what git-local writes, always canonical.
	if j.Before.Exists {
		if _, err := roles.Decode(j.Before.Data); err != nil {
			return err
		}
	}
	if j.After.Exists {
		set, err := roles.Decode(j.After.Data)
		if err != nil {
			return err
		}
		canonical, err := roles.Encode(set)
		if err != nil || !bytes.Equal(canonical, j.After.Data) {
			return errors.New("noncanonical roles journal image")
		}
	}
	found := false
	last := ""
	for _, src := range j.Sources {
		if src.ID <= last {
			return errors.New("unordered or duplicate journal sources")
		}
		last = src.ID
		if err := validateSource(src); err != nil {
			return err
		}
		found = found || src.ID == j.WorkspaceID
	}
	if !found {
		return errors.New("roles journal workspace is not registered")
	}
	return nil
}
