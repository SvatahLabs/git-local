package selection

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// For a healthy selection a scoped scan finds what a full one finds there.
func TestScopedScanMatchesTheFullOne(t *testing.T) {
	r, e := fixture(t)
	ctx := context.Background()
	for _, p := range []string{"a/one", "a/two/x", "a/two/y", "a/two/out/z", "a/twofold", "b", "c/d/e"} {
		write(t, r, p)
	}
	state := mustCanonical(t, State{SchemaVersion: 2, Include: []Rule{{"a", "directory"}, {"b", "file"}, {"c/d", "directory"}, {"gone", "directory"}}, Exclude: []string{"a/two/out"}})
	full, err := e.Validate(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	in := func(scope []string, path string) bool {
		for _, root := range scope {
			if within(root, path) {
				return true
			}
		}
		return false
	}
	for _, scope := range [][]string{{"a"}, {"a/one"}, {"a/two"}, {"a/two/x", "b"}, {"c/d/e", "gone"}, {"a", "b", "c/d", "gone"}} {
		got, err := e.ValidateScope(ctx, state, scope)
		if err != nil {
			t.Fatal(scope, err)
		}
		entries, dirs, missing := []Entry{}, []string{}, []Rule{}
		for _, entry := range full.Entries {
			if in(scope, entry.Path) {
				entries = append(entries, entry)
			}
		}
		for _, dir := range full.Directories {
			if in(scope, dir) {
				dirs = append(dirs, dir)
			}
		}
		for _, rule := range full.Missing {
			if in(scope, rule.Path) {
				missing = append(missing, rule)
			}
		}
		if !reflect.DeepEqual(got.Entries, entries) || !reflect.DeepEqual(append([]string{}, got.Directories...), dirs) || !reflect.DeepEqual(got.Missing, missing) || !reflect.DeepEqual(got.State, full.State) {
			t.Errorf("%v: got %+v", scope, got)
		}
	}
	for _, path := range []string{"a/two/out", "a/two/out/z", "elsewhere", "b/below-a-file"} {
		if _, err := e.ValidateScope(ctx, state, []string{path}); err == nil || !strings.Contains(err.Error(), "outside the current local selection") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if got, err := e.ValidateScope(ctx, state, []string{"a/new/deep"}); err != nil || !reflect.DeepEqual(got.Missing, []Rule{{"a/new/deep", "file"}}) || len(got.Entries) != 0 {
		t.Error(got, err)
	}
	// A repository above the path is found too.
	r.Git("init", "-q", filepath.Join(r.Root, "a/two"))
	if _, err := e.ValidateScope(ctx, state, []string{"a/two/x"}); err == nil {
		t.Error("path inside another repository accepted")
	}
	if _, err := e.ValidateScope(ctx, state, []string{"a/one"}); err != nil {
		t.Error(err)
	}
}
