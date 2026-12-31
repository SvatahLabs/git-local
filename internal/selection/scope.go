package selection

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// ValidateScope is Validate for the given selected paths only. It neither
// looks at nor reports anything elsewhere in the selection, apart from the
// spelling of the rules. A path that no longer exists is listed in Missing.
func (e *Engine) ValidateScope(ctx context.Context, s State, scope []string) (Plan, error) {
	n, err := Canonical(s)
	if err != nil {
		return Plan{}, err
	}
	part := n
	part.Include, part.Exclude = []Rule{}, []string{}
	absent := map[string]bool{}
	for _, path := range scope {
		i := slices.IndexFunc(n.Include, func(r Rule) bool { return covers(r, path) })
		if i < 0 || n.Excluded(path) {
			return Plan{}, fmt.Errorf("path %q is outside the current local selection", path)
		}
		rule := n.Include[i]
		if path != rule.Path {
			if err = e.boundaries(rule.Path); err != nil {
				return Plan{}, err
			}
			kind, err := e.below(rule.Path, path)
			if err != nil {
				return Plan{}, err
			}
			absent[path] = kind == ""
			rule = Rule{path, "file"}
			if kind != "" {
				rule.Kind = kind
			}
		}
		part.Include = append(part.Include, rule)
		for _, p := range n.Exclude {
			if within(path, p) {
				part.Exclude = append(part.Exclude, p)
			}
		}
	}
	if part, err = Canonical(part); err != nil {
		return Plan{}, err
	}
	return e.scan(ctx, n, part, absent)
}

// below returns the kind of path, which lies below the selected directory
// root, or "" when a walk from root wouldn't reach it. A repository or worktree
// on the way, or at path itself, is an error: a walk skips or refuses it, so
// the caller would take its files for deleted.
func (e *Engine) below(root, path string) (string, error) {
	dir := root
	for _, name := range strings.Split(strings.TrimPrefix(path, root+"/"), "/") {
		entries, kind, err := e.directory(dir)
		if err != nil || kind != "directory" {
			return "", err
		}
		next := dir + "/" + name
		if !slices.ContainsFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == name }) {
			// Some file systems find a name under another spelling, which a
			// walk would report differently.
			if _, err = e.files.Lstat(next); err == nil {
				return "", fmt.Errorf("path %q has another spelling on disk; use the name that a directory listing shows", next)
			}
			if os.IsNotExist(err) {
				return "", nil
			}
			return "", err
		}
		dir = next
	}
	_, kind, err := e.directory(path)
	return kind, err
}

// directory lists path if it is a directory, and returns "" as the kind if it
// doesn't exist.
func (e *Engine) directory(path string) ([]fs.DirEntry, string, error) {
	fi, err := e.files.Lstat(path)
	if os.IsNotExist(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if !fi.IsDir() {
		return nil, "file", nil
	}
	entries, err := e.files.ReadDir(path)
	if err != nil {
		return nil, "", err
	}
	if nested := e.nested(path, entries); nested != nil {
		return nil, "", nested
	}
	return entries, "directory", nil
}
