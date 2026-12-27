package history

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const skipped = "skipped linked worktree"

func contains(list []string, text string) bool {
	return strings.Contains(strings.Join(list, "\n"), text)
}

// A linked worktree below a selected folder used to stop every snapshot, also
// in the repository's other worktrees (GL-197).
func TestSnapshotsSkipOwnLinkedWorktrees(t *testing.T) {
	r, g, w := fixture(t)
	r.Commit()
	ctx := context.Background()
	write(t, r.Root, ".claude/settings.json", []byte("one\n"))
	write(t, r.Root, ".claude/worktrees/w1/old.md", []byte("saved before the folder became a worktree\n"))
	change(t, g, r.Root, true, ".claude")
	before := save(t, g, r.Root)
	if err := os.RemoveAll(filepath.Join(r.Root, ".claude/worktrees/w1")); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(r.Root, ".claude/worktrees/w1")
	r.Git("worktree", "add", "-q", "--detach", nested)
	write(t, nested, "secret.md", []byte("another checkout's\n"))
	write(t, r.Root, ".claude/settings.json", []byte("two\n"))

	status, err := Status(ctx, g, r.Root)
	if err != nil || !contains(status.Warnings, skipped+` ".claude/worktrees/w1"`) {
		t.Fatal(status.Warnings, err)
	}
	after, err := Commit(ctx, g, r.Root, "skip")
	if err != nil || !after.Changed || after.ID == before.ID || len(after.Warnings) != 1 || !contains(after.Warnings, skipped) {
		t.Fatal(after, err)
	}
	tree := string(gitHistory(t, g, w, "ls-tree", "-r", "--name-only", after.ID))
	if !strings.Contains(tree, ".claude/settings.json") || strings.Contains(tree, "w1") {
		t.Fatal(tree)
	}
	if old := string(gitHistory(t, g, w, "ls-tree", "-r", "--name-only", before.ID)); !strings.Contains(old, "w1/old.md") {
		t.Fatal("earlier snapshot lost a file", old)
	}
	// Nothing below the worktree shows up as untracked in the project.
	if out := r.Git("status", "--porcelain"); strings.Contains(string(out), ".claude") {
		t.Fatal(string(out))
	}
}

func TestWorktreeAddedOrRemovedDuringASnapshot(t *testing.T) {
	r, g, w := fixture(t)
	r.Commit()
	ctx := context.Background()
	write(t, r.Root, ".claude/settings.json", []byte("one\n"))
	write(t, r.Root, ".claude/worktrees/keep", []byte("k\n"))
	change(t, g, r.Root, true, ".claude")
	nested := filepath.Join(r.Root, ".claude/worktrees/w1")
	at := func(step func()) fault {
		return func(point string) error {
			if point == "files-tree" {
				step()
			}
			return nil
		}
	}
	added, err := commitWithOptions(ctx, g, r.Root, "added", "", nil, at(func() { r.Git("worktree", "add", "-q", "--detach", nested) }))
	if err != nil {
		t.Fatal(err)
	}
	write(t, r.Root, ".claude/settings.json", []byte("two\n"))
	removed, err := commitWithOptions(ctx, g, r.Root, "removed", "", nil, at(func() { r.Git("worktree", "remove", "--force", nested) }))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{added.ID, removed.ID} {
		if tree := string(gitHistory(t, g, w, "ls-tree", "-r", "--name-only", id)); strings.Contains(tree, "w1") || !strings.Contains(tree, "settings.json") {
			t.Fatal(tree)
		}
	}
}

func TestNestedRepositoryErrorSaysNothingWasSavedAndHowToFixIt(t *testing.T) {
	r, g, _ := fixture(t)
	r.Commit()
	ctx := context.Background()
	write(t, r.Root, "notes/a", []byte("a\n"))
	change(t, g, r.Root, true, "notes")
	save(t, g, r.Root)
	write(t, r.Root, "notes/a", []byte("b\n"))
	r.Git("init", "-q", filepath.Join(r.Root, "notes/my clone"))
	_, err := Commit(ctx, g, r.Root, "blocked")
	if err == nil || !strings.HasPrefix(err.Error(), `nothing was saved: nested repository or Git metadata at "notes/my clone"`) || !strings.Contains(err.Error(), "local untrack 'notes/my clone'") {
		t.Fatal(err)
	}
	if _, err = Status(ctx, g, r.Root); err == nil || !strings.Contains(err.Error(), "local untrack 'notes/my clone'") || strings.Contains(err.Error(), "nothing was saved") {
		t.Fatal(err)
	}
	change(t, g, r.Root, false, "notes/my clone")
	if result, err := Commit(ctx, g, r.Root, "fixed"); err != nil || !result.Changed {
		t.Fatal(result, err)
	}
}
