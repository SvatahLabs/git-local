package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

const outside = "problem outside the paths of this commit"

// A problem in one selected folder used to stop a commit of named files in
// another one (GL-198).
func TestScopedCommitIsNotStoppedByProblemsElsewhere(t *testing.T) {
	cases := map[string]func(t *testing.T, r *testutil.Repo){
		"another repository": func(t *testing.T, r *testutil.Repo) {
			r.Git("init", "-q", filepath.Join(r.Root, "other/clone"))
		},
		"a path the project tracks": func(t *testing.T, r *testutil.Repo) { r.Git("add", "-f", "other/kept") },
		"a changed kind": func(t *testing.T, r *testutil.Repo) {
			if err := os.Remove(filepath.Join(r.Root, "single")); err != nil {
				t.Fatal(err)
			}
			write(t, r.Root, "single/now-a-folder", []byte("x"))
		},
		"an overridden ignore rule": func(t *testing.T, r *testutil.Repo) {
			write(t, r.Root, ".gitignore", []byte("!other/\n!other/**\n"))
		},
	}
	if runtime.GOOS != "windows" {
		cases["a hard link"] = func(t *testing.T, r *testutil.Repo) {
			if err := os.Link(filepath.Join(r.Root, "other/kept"), filepath.Join(r.Root, "other/twin")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			r, g, w := fixture(t)
			r.Commit()
			ctx := context.Background()
			write(t, r.Root, "notes/a", []byte("one"))
			write(t, r.Root, "notes/b", []byte("one"))
			write(t, r.Root, "other/kept", []byte("kept"))
			write(t, r.Root, "single", []byte("single"))
			change(t, g, r.Root, true, "notes", "other", "single")
			save(t, g, r.Root)
			breakIt(t, r)
			write(t, r.Root, "notes/a", []byte("two"))
			write(t, r.Root, "notes/b", []byte("another writer's"))
			result, err := CommitScoped(ctx, g, r.Root, "one file", "me", []string{"notes/a"})
			if err != nil || !result.Changed || !contains(result.Warnings, outside) {
				t.Fatal(result, err)
			}
			for path, want := range map[string]string{"notes/a": "two", "notes/b": "one", "other/kept": "kept", "single": "single"} {
				if got := string(gitHistory(t, g, w, "cat-file", "blob", result.ID+":files/"+path)); got != want {
					t.Errorf("%s: saved %q, want %q", path, got, want)
				}
			}
			if _, err = Commit(ctx, g, r.Root, "everything"); err == nil {
				t.Fatal("a commit of the whole selection accepted the problem")
			}
			bad := "other"
			if name == "a changed kind" {
				bad = "single"
			}
			if _, err = CommitScoped(ctx, g, r.Root, "in scope", "me", []string{"notes/a", bad}); err == nil {
				t.Fatal("a problem inside the scope was accepted")
			}
		})
	}
}

func TestScopedCommitIsNotStoppedByAnotherWorktree(t *testing.T) {
	r, g, _ := fixture(t)
	r.Commit()
	ctx := context.Background()
	write(t, r.Root, "notes/a", []byte("one"))
	change(t, g, r.Root, true, "notes")
	linked := filepath.Join(testutil.TempDir(t), "linked")
	r.Git("worktree", "add", "-q", "--detach", linked)
	other, err := workspace.Init(ctx, g, linked)
	if err != nil {
		t.Fatal(err)
	}
	write(t, linked, "drafts/a", []byte("x"))
	change(t, g, linked, true, "drafts")
	r.Git("init", "-q", filepath.Join(linked, "drafts/clone"))
	if _, err = Commit(ctx, g, r.Root, "everything"); err == nil {
		t.Fatal("a commit of the whole selection accepted the problem")
	}
	result, err := CommitScoped(ctx, g, r.Root, "one file", "", []string{"notes/a"})
	if err != nil || !result.Changed || !contains(result.Warnings, outside+" in workspace "+other.WorkspaceID) {
		t.Fatal(result, err)
	}
}

func TestScopedCommitOfPathsThatAWalkWouldNotReach(t *testing.T) {
	r, g, w := fixture(t)
	r.Commit()
	ctx := context.Background()
	for _, path := range []string{"notes/a", "notes/dir/b", "notes/keep", "notes/w1/old"} {
		write(t, r.Root, path, []byte("one"))
	}
	change(t, g, r.Root, true, "notes")
	first := save(t, g, r.Root)
	tree := func(id string) string {
		return string(gitHistory(t, g, w, "ls-tree", "-r", "--name-only", id+":files"))
	}
	remove := func(path string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(r.Root, path)); err != nil {
			t.Fatal(err)
		}
	}
	// Deleted, also when its folder is a file now.
	remove("notes/a")
	remove("notes/dir")
	write(t, r.Root, "notes/dir", []byte("a file now"))
	result, err := CommitScoped(ctx, g, r.Root, "deleted", "", []string{"notes/a", "notes/dir/b"})
	if err != nil || tree(result.ID) != "notes/keep\nnotes/w1/old\n" {
		t.Fatal(tree(result.ID), err)
	}
	// What a skipped worktree now covers isn't taken for deleted.
	remove("notes/w1")
	r.Git("worktree", "add", "-q", "--detach", filepath.Join(r.Root, "notes/w1"))
	for _, path := range []string{"notes/w1", "notes/w1/old"} {
		if _, err = CommitScoped(ctx, g, r.Root, "worktree", "", []string{path}); err == nil || !strings.Contains(err.Error(), "nothing was saved") {
			t.Fatal(path, err)
		}
	}
	// Another spelling of a name isn't saved as a second file.
	if _, statErr := os.Lstat(filepath.Join(r.Root, "notes/KEEP")); statErr == nil {
		write(t, r.Root, "notes/keep", []byte("two"))
		if _, err = CommitScoped(ctx, g, r.Root, "spelling", "", []string{"notes/KEEP"}); err == nil || !strings.Contains(err.Error(), "another spelling") {
			t.Fatal(err)
		}
	}
	if !strings.Contains(tree(first.ID), "notes/dir/b") {
		t.Fatal("the earlier snapshot changed")
	}
}

func TestScopedCommitRechecksItsOwnPathsOnly(t *testing.T) {
	r, g, _ := fixture(t)
	r.Commit()
	ctx := context.Background()
	write(t, r.Root, "notes/a", []byte("one"))
	write(t, r.Root, "other/kept", []byte("one"))
	change(t, g, r.Root, true, "notes", "other")
	during := func(step func()) fault {
		return func(point string) error {
			if point == "files-tree" {
				step()
			}
			return nil
		}
	}
	if _, err := commitWithOptions(ctx, g, r.Root, "elsewhere", "", []string{"notes/a"}, during(func() {
		write(t, r.Root, "other/new", []byte("another writer's"))
		r.Git("init", "-q", filepath.Join(r.Root, "other/clone"))
	})); err != nil {
		t.Fatal(err)
	}
	write(t, r.Root, "notes/a", []byte("two"))
	if _, err := commitWithOptions(ctx, g, r.Root, "here", "", []string{"notes"}, during(func() {
		write(t, r.Root, "notes/new", []byte("late"))
	})); !errors.Is(err, storage.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := commitWithOptions(ctx, g, r.Root, "rules", "", []string{"notes/a"}, during(func() {
		write(t, r.Root, ".gitignore", []byte("!notes/\n!notes/**\n"))
	})); !errors.Is(err, storage.ErrConflict) {
		t.Fatal(err)
	}
}
