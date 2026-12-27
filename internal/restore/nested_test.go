package restore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SvatahLabs/git-local/internal/selection"
)

// Snapshots skip a linked worktree below a selected folder; a restore must
// not write, replace or delete anything in one either (GL-197).
func TestRestoreLeavesLinkedWorktreesAlone(t *testing.T) {
	t.Parallel()
	repo, r, _ := fixture(t)
	root := repo.Root
	nested := filepath.Join(root, "cfg/w1")
	write(t, root, "cfg/settings", "one")
	write(t, root, "cfg/w1", "a file where the worktree will be")
	track(t, r, root, true, "cfg")
	asFile := save(t, r, root)
	remove(t, root, "cfg/w1")
	write(t, root, "cfg/w1/a", "old")
	asFolder := save(t, r, root)
	if err := os.RemoveAll(nested); err != nil {
		t.Fatal(err)
	}
	repo.Git("worktree", "add", "-q", "--detach", nested)
	write(t, nested, "a", "the worktree's own")
	write(t, root, "cfg/settings", "two")
	untouched := func() {
		t.Helper()
		if b, err := os.ReadFile(filepath.Join(nested, "a")); err != nil || string(b) != "the worktree's own" {
			t.Fatal(string(b), err)
		}
		if out := repo.At(nested, "status", "--porcelain"); string(out) != "?? a\n" {
			t.Fatal(string(out))
		}
	}
	// The latest snapshot still has cfg/w1/a: restoring it would overwrite the
	// worktree's file, going back to the first would delete it.
	var refused *selection.NestedError
	if _, err := Execute(ctx, r, root, "", asFolder, []string{"cfg"}, true); !errors.As(err, &refused) || !refused.Own {
		t.Fatal(err)
	}
	untouched()
	if _, err := Execute(ctx, r, root, "", asFile, []string{"cfg"}, true); err == nil {
		t.Fatal("replaced a worktree")
	}
	untouched()
	save(t, r, root)
	if _, err := Execute(ctx, r, root, "", asFile, []string{"cfg"}, true); err == nil {
		t.Fatal("replaced a worktree with a file")
	}
	untouched()
	if _, err := Execute(ctx, r, root, "", asFolder, []string{"cfg/settings"}, true); err != nil {
		t.Fatal(err)
	}
	untouched()
	if b, err := os.ReadFile(filepath.Join(root, "cfg/settings")); err != nil || string(b) != "one" {
		t.Fatal(string(b), err)
	}
}
