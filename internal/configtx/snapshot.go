package configtx

import (
	"context"
	"fmt"
	"github.com/SvatahLabs/git-local/internal/exclude"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// WithSelection holds the common mutation lock through capture and publication.
// recheck detects edits to every configuration input and verifies current ignores.
func WithSelection(ctx context.Context, r *gitexec.Runner, cwd string, fn func(workspace.Context, selection.State, func() error) error) ([]string, error) {
	return withSelection(ctx, r, cwd, nil, fn)
}

// WithScope is WithSelection for an operation on the selected paths that scope
// returns. Only a problem with those paths is an error; one anywhere else in
// the selections of the repository's workspaces is returned as a warning.
func WithScope(ctx context.Context, r *gitexec.Runner, cwd string, scope func(workspace.Context, selection.State) ([]string, error), fn func(workspace.Context, selection.State, func() error) error) ([]string, error) {
	return withSelection(ctx, r, cwd, scope, fn)
}

func withSelection(ctx context.Context, r *gitexec.Runner, cwd string, scope func(workspace.Context, selection.State) ([]string, error), fn func(workspace.Context, selection.State, func() error) error) ([]string, error) {
	s, err := open(ctx, r, cwd)
	if err != nil {
		return nil, err
	}
	defer s.close()
	pending, err := s.pending()
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		return nil, s.pendingError(pending[0])
	}
	var state selection.State
	for _, src := range s.sources {
		if src.ID == s.w.WorkspaceID {
			state, err = src.state()
			if err != nil {
				return nil, err
			}
		}
	}
	before, err := readImage(s.common, "info/exclude")
	if err != nil {
		return nil, err
	}
	all, err := states(s.sources, "", nil)
	if err != nil {
		return nil, err
	}
	patterns, alternates, err := s.compile(all)
	if err != nil {
		return nil, err
	}
	if _, err = exclude.UserBytes(before.Data, patterns, alternates...); err != nil {
		return nil, err
	}
	check := func() ([]string, error) { return s.verify(ctx, s.w.WorkspaceID, state, false) }
	var paths []string
	if scope != nil {
		if paths, err = scope(*s.w, state); err != nil {
			return nil, err
		}
		check = func() ([]string, error) { return nil, s.verifyScope(ctx, state, paths) }
	}
	warnings, err := check()
	if err == nil && scope != nil {
		warnings, err = s.verifyOutside(ctx, state)
	}
	if err != nil {
		return warnings, err
	}
	recheck := func() error {
		actual, e := s.readSources()
		if e != nil {
			return e
		}
		if len(actual) != len(s.sources) {
			return fmt.Errorf("%w: configuration changed during capture", storage.ErrConflict)
		}
		for i, src := range actual {
			old := s.sources[i]
			if src.ID != old.ID || !same(src.Record, old.Record) || !same(src.Selection, old.Selection) {
				return fmt.Errorf("%w: configuration changed during capture", storage.ErrConflict)
			}
		}
		now, e := readImage(s.common, "info/exclude")
		if e != nil {
			return e
		}
		if !same(now, before) {
			return fmt.Errorf("%w: ignore rules changed during capture", storage.ErrConflict)
		}
		pending, e := s.pending()
		if e != nil {
			return e
		}
		if len(pending) > 0 {
			return s.pendingError(pending[0])
		}
		more, e := check()
		warnings = append(warnings, more...)
		return e
	}
	err = fn(*s.w, state, recheck)
	return uniqueWarnings(warnings), err
}
