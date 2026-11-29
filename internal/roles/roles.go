// Package roles models the repository-level roles of context paths: which
// selected paths a linked worktree shares with the main checkout (mirrored)
// and which only the main checkout edits (main-only). A path without a role
// is per-worktree, the behavior of every repository without roles. The set is
// recorded once per repository, in <git-common-dir>/gitlocal/roles.json, in the
// main workspace's path space.
package roles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/SvatahLabs/git-local/internal/storage"
)

// SchemaVersion is the version of roles.json this release reads and writes.
const SchemaVersion = 1

// File is roles.json's path in the private state directory.
const File = "roles.json"

// Roles a path can have. PerWorktree is never recorded: it is the default.
const (
	Mirrored    = "mirrored"
	MainOnly    = "main-only"
	PerWorktree = "per-worktree"
)

// Entry gives one selected path a role; Kind is the path's selection kind,
// file or directory.
type Entry struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	Role string `json:"role"`
}

// Set is the content of roles.json.
type Set struct {
	SchemaVersion int     `json:"schemaVersion"`
	Roles         []Entry `json:"roles"`
}

// Empty is a set without roles.
func Empty() Set { return Set{SchemaVersion: SchemaVersion, Roles: []Entry{}} }

// ValidRole reports whether role can be recorded.
func ValidRole(role string) bool { return role == Mirrored || role == MainOnly }

func within(parent, path string) bool { return path == parent || strings.HasPrefix(path, parent+"/") }

// Covers reports whether e's path is path or, for a directory, one of its
// ancestors.
func (e Entry) Covers(path string) bool {
	return e.Path == path || e.Kind == "directory" && within(e.Path, path)
}

// Canonical validates s and returns an independent copy sorted by path.
// Paths are literal repository-relative selection paths; one role can't hold
// another (a role inside a directory with a role would be ambiguous).
func Canonical(s Set) (Set, error) {
	if s.SchemaVersion != SchemaVersion {
		return Set{}, errors.New("unsupported roles schema")
	}
	n := Empty()
	n.Roles = append(n.Roles, s.Roles...)
	for _, e := range n.Roles {
		if err := storage.ValidateSelectionPath(e.Path); err != nil {
			return Set{}, fmt.Errorf("invalid role path %q: %w", e.Path, err)
		}
		if e.Kind != "file" && e.Kind != "directory" {
			return Set{}, fmt.Errorf("invalid role kind for %q", e.Path)
		}
		if !ValidRole(e.Role) {
			return Set{}, fmt.Errorf("invalid role %q for %q", e.Role, e.Path)
		}
	}
	sort.Slice(n.Roles, func(i, j int) bool { return n.Roles[i].Path < n.Roles[j].Path })
	for i := range n.Roles {
		for j := range n.Roles {
			if i != j && n.Roles[j].Covers(n.Roles[i].Path) {
				return Set{}, fmt.Errorf("role for %q is inside the role for %q", n.Roles[i].Path, n.Roles[j].Path)
			}
		}
	}
	return n, nil
}

// Lookup returns the entry whose path covers path.
func (s Set) Lookup(path string) (Entry, bool) {
	for _, e := range s.Roles {
		if e.Covers(path) {
			return e, true
		}
	}
	return Entry{}, false
}

// With returns s with path's role replaced by e, or removed when e is nil.
func (s Set) With(path string, e *Entry) (Set, error) {
	n := Empty()
	for _, old := range s.Roles {
		if old.Path != path {
			n.Roles = append(n.Roles, old)
		}
	}
	if e != nil {
		n.Roles = append(n.Roles, *e)
	}
	return Canonical(n)
}

// Paths returns the paths with role.
func (s Set) Paths(role string) []Entry {
	out := []Entry{}
	for _, e := range s.Roles {
		if e.Role == role {
			out = append(out, e)
		}
	}
	return out
}

// Decode parses and validates roles.json content strictly.
func Decode(data []byte) (Set, error) {
	var s Set
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return Set{}, fmt.Errorf("invalid %s: %w", File, err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return Set{}, fmt.Errorf("invalid %s: trailing data", File)
	}
	if s.Roles == nil {
		return Set{}, fmt.Errorf("invalid %s: missing roles", File)
	}
	c, err := Canonical(s)
	if err != nil {
		return Set{}, fmt.Errorf("invalid %s: %w", File, err)
	}
	return c, nil
}

// Encode returns the canonical bytes of s.
func Encode(s Set) ([]byte, error) {
	c, err := Canonical(s)
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Limit is the size limit of roles.json.
const Limit = 1 << 20

// Read reads roles.json from the private state directory meta. A missing file
// is the empty set.
func Read(meta *storage.Dir) (Set, error) {
	data, err := meta.ReadFile(File, Limit)
	if err != nil {
		if os.IsNotExist(err) {
			return Empty(), nil
		}
		return Set{}, err
	}
	return Decode(data)
}
