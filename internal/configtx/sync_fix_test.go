package configtx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// unsyncedFixture is syncFixture without the first sync: the worktree has no
// sync state yet, as after init --from.
func unsyncedFixture(t *testing.T) syncRig {
	t.Helper()
	r, g, _ := fixture(t)
	r.Commit()
	ctx := context.Background()
	put(t, r.Root, ".handovers/page.md", "one\ntwo\nthree\n")
	if _, err := Change(ctx, g, r.Root, true, ".handovers"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(testutil.TempDir(t), "linked")
	r.Git("worktree", "add", "-qb", "linked", linked)
	lw, err := workspace.Init(ctx, g, linked)
	if err != nil {
		t.Fatal(err)
	}
	put(t, linked, ".handovers/page.md", "one\ntwo\nthree\n")
	if _, err = Change(ctx, g, linked, true, ".handovers"); err != nil {
		t.Fatal(err)
	}
	return syncRig{repo: r, g: g, main: r.Root, wt: linked, w: lw}
}

// conflictFor returns the reported conflict for p, printed with its fields.
func conflictFor(res SyncResult, p string) (string, bool) {
	for _, c := range res.Conflicts {
		if c.Path == p {
			return fmt.Sprintf("%+v", c), true
		}
	}
	return "", false
}

func noPending(t *testing.T, rig syncRig) {
	t.Helper()
	if pending, err := Pending(context.Background(), rig.g, rig.main); err != nil || len(pending) != 0 {
		t.Fatal("sync left a journal", pending, err)
	}
}

// GL-154 fix pass #8: only the copies sync writes are skipped; a user file
// whose name merely contains ".conflict-" is carried.
func TestSyncCarriesUserFilesNamedLikeConflicts(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/plan.conflict-notes.md", "mine\n")
	res := rig.sync(t, true)
	if !reflect.DeepEqual(res.Outbound, []string{".handovers/plan.conflict-notes.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/plan.conflict-notes.md", "mine\n")
}

// GL-154 fix pass #6: --outbound-only never writes the worktree, not even a
// conflict copy; the next full sync brings the copy.
func TestSyncOutboundOnlyConflictCopyGoesToMainOnly(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/page.md", "one\nTWO-wt\nthree\n")
	put(t, rig.main, ".handovers/page.md", "one\nTWO-main\nthree\n")
	res := rig.sync(t, false)
	if len(res.Conflicts) != 1 || res.Conflicts[0].Copy == "" || len(res.WorktreePaths) != 0 {
		t.Fatal(res)
	}
	copyPath := res.Conflicts[0].Copy
	expect(t, rig.main, copyPath, "one\nTWO-wt\nthree\n")
	expect(t, rig.wt, copyPath, "")
	expect(t, rig.wt, ".handovers/page.md", "one\nTWO-wt\nthree\n")
	// A copy left by another worktree ("linked-2") stays in main.
	put(t, rig.main, ".handovers/other.md.conflict-linked-2-1", "theirs\n")
	res = rig.sync(t, true)
	expect(t, rig.wt, ".handovers/other.md.conflict-linked-2-1", "")
	if !reflect.DeepEqual(res.Inbound, []string{copyPath}) && !reflect.DeepEqual(res.Inbound, []string{".handovers/page.md", copyPath}) {
		t.Fatal(res)
	}
	expect(t, rig.wt, copyPath, "one\nTWO-wt\nthree\n")
	if res = rig.sync(t, true); res.TransactionID != "" {
		t.Fatal("copy carried twice", res)
	}
}

// GL-154 fix pass #3: a folder that became a symbolic link is reported, not
// read as every file under it deleted.
func TestSyncReportsSymbolicLinksInsteadOfDeleting(t *testing.T) {
	for _, linked := range []string{".handovers/sub", ".handovers"} {
		t.Run(linked, func(t *testing.T) {
			rig := syncFixture(t)
			put(t, rig.main, ".handovers/sub/a.md", "a\n")
			rig.sync(t, true)
			expect(t, rig.wt, ".handovers/sub/a.md", "a\n")
			elsewhere := filepath.Join(testutil.TempDir(t), "elsewhere")
			if err := os.Rename(filepath.Join(rig.wt, linked), elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(rig.wt, linked)); err != nil {
				t.Fatal(err)
			}
			res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true})
			if err != nil {
				t.Fatal(err)
			}
			noPending(t, rig)
			expect(t, rig.main, ".handovers/sub/a.md", "a\n")
			if linked == ".handovers" {
				expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
			}
			c, ok := conflictFor(res, ".handovers/sub/a.md")
			if !ok || !strings.Contains(c, "symbolic link") || len(res.Outbound) != 0 {
				t.Fatal(res)
			}
		})
	}
}

// GL-154 fix pass #4: a folder replaced by a file, on either side, is a
// reported conflict planned before any journal, not a sync that stops halfway.
func TestSyncReportsAFolderReplacedByAFile(t *testing.T) {
	for _, side := range []string{"worktree", "main"} {
		t.Run(side, func(t *testing.T) {
			rig := syncFixture(t)
			put(t, rig.main, ".handovers/sub/a.md", "a\n")
			rig.sync(t, true)
			root := rig.wt
			if side == "main" {
				root = rig.main
			}
			if err := os.RemoveAll(filepath.Join(root, ".handovers/sub")); err != nil {
				t.Fatal(err)
			}
			put(t, root, ".handovers/sub", "now a file\n")
			res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true})
			if err != nil {
				t.Fatal(err)
			}
			noPending(t, rig)
			if res.TransactionID != "" {
				t.Fatal("a journal was written", res)
			}
			for _, p := range []string{".handovers/sub", ".handovers/sub/a.md"} {
				if c, ok := conflictFor(res, p); !ok || !strings.Contains(c, "folder") {
					t.Fatal(p, res)
				}
			}
			other := rig.main
			if side == "main" {
				other = rig.wt
			}
			expect(t, root, ".handovers/sub", "now a file\n")
			expect(t, other, ".handovers/sub/a.md", "a\n")
			// Once both sides agree, sync carries on.
			if err := os.RemoveAll(filepath.Join(other, ".handovers/sub")); err != nil {
				t.Fatal(err)
			}
			put(t, other, ".handovers/sub", "now a file\n")
			if res = rig.sync(t, true); len(res.Conflicts) != 0 {
				t.Fatal(res)
			}
		})
	}
}

// GL-154 fix pass #2: renaming a file only in case never loses it. On a
// case-insensitive file system the two names are one file, so the rename is
// reported until the other checkout makes it too.
func TestSyncCaseOnlyRenameKeepsTheFile(t *testing.T) {
	rig := syncFixture(t)
	_, err := os.Stat(filepath.Join(rig.main, ".handovers/PAGE.MD"))
	folded := err == nil
	if err = os.Rename(filepath.Join(rig.wt, ".handovers/page.md"), filepath.Join(rig.wt, ".handovers/Page.md")); err != nil {
		t.Fatal(err)
	}
	res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	noPending(t, rig)
	names := func(root string) []string {
		entries, err := os.ReadDir(filepath.Join(root, ".handovers"))
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	for _, root := range []string{rig.main, rig.wt} {
		if got := names(root); len(got) != 1 || !strings.EqualFold(got[0], "page.md") {
			t.Fatal(root, got, res)
		}
	}
	if !folded {
		expect(t, rig.main, ".handovers/Page.md", "one\ntwo\nthree\n")
		return
	}
	if c, ok := conflictFor(res, ".handovers/Page.md"); !ok || !strings.Contains(c, "case") {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
	expect(t, rig.wt, ".handovers/Page.md", "one\ntwo\nthree\n")
	if err = os.Rename(filepath.Join(rig.main, ".handovers/page.md"), filepath.Join(rig.main, ".handovers/Page.md")); err != nil {
		t.Fatal(err)
	}
	if res = rig.sync(t, true); len(res.Conflicts) != 0 || len(res.Outbound)+len(res.Inbound) != 0 {
		t.Fatal(res)
	}
	if got := names(rig.main); !reflect.DeepEqual(got, []string{"Page.md"}) {
		t.Fatal(got)
	}
}

// GL-154 fix pass #5: resuming a first sync that used seed bases keeps the
// bases of the files it didn't touch, so a later deletion is carried rather
// than undone.
func TestSyncResumeOfASeededFirstSyncKeepsUntouchedBases(t *testing.T) {
	rig := unsyncedFixture(t)
	ctx := context.Background()
	put(t, rig.main, ".handovers/keep.md", "keep\n")
	put(t, rig.wt, ".handovers/keep.md", "keep\n")
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	seedBases := map[string][]byte{".handovers/page.md": []byte("one\ntwo\nthree\n"), ".handovers/keep.md": []byte("keep\n")}
	res, err := syncRun(ctx, rig.g, rig.wt, SyncOptions{Inbound: true, SeedBases: seedBases}, func(name string) error {
		if name == "before-state" {
			return errors.New("stop")
		}
		return nil
	})
	if err == nil || res.TransactionID == "" {
		t.Fatal("fault missed", res, err)
	}
	if _, err = RecoverSync(ctx, rig.g, rig.wt, res.TransactionID, false); err != nil {
		t.Fatal(err)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	if err = os.Remove(filepath.Join(rig.wt, ".handovers/keep.md")); err != nil {
		t.Fatal(err)
	}
	if res = rig.sync(t, true); !reflect.DeepEqual(res.Outbound, []string{".handovers/keep.md"}) || len(res.Conflicts) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/keep.md", "")
	expect(t, rig.wt, ".handovers/keep.md", "")
}

// GL-154 fix pass #1: a file both checkouts have with no common version is
// carried only when one side just adds lines to the other.
func TestSyncWithoutABaseCarriesOnlyPureInsertions(t *testing.T) {
	rig := unsyncedFixture(t)
	put(t, rig.main, ".handovers/stale.md", "a\nb\nc\n")
	put(t, rig.wt, ".handovers/stale.md", "a\nb\n")
	put(t, rig.main, ".handovers/ahead.md", "a\n")
	put(t, rig.wt, ".handovers/ahead.md", "a\nb\n")
	put(t, rig.main, ".handovers/apart.md", "main\n")
	put(t, rig.wt, ".handovers/apart.md", "worktree\n")
	res := rig.sync(t, true)
	if !reflect.DeepEqual(res.Inbound, []string{".handovers/stale.md"}) || !reflect.DeepEqual(res.Outbound, []string{".handovers/ahead.md"}) {
		t.Fatal(res)
	}
	if c, ok := conflictFor(res, ".handovers/apart.md"); !ok || !strings.Contains(c, "conflict-") || len(res.Conflicts) != 1 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/stale.md", "a\nb\nc\n")
	expect(t, rig.wt, ".handovers/stale.md", "a\nb\nc\n")
	expect(t, rig.main, ".handovers/ahead.md", "a\nb\n")
	expect(t, rig.main, ".handovers/apart.md", "main\n")
}
