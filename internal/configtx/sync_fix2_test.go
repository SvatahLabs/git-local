package configtx

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// fsFoldsCase reports whether the file system under root treats names that
// differ only in case as one file.
func fsFoldsCase(t *testing.T, root string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(root, ".handovers/PAGE.MD"))
	return err == nil
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// GL-154 fix pass 2 #3: a mirrored file over the 16 MiB limit is a conflict
// of its own; the other files are still carried.
func TestSyncOversizedFileIsAConflictOfItsOwn(t *testing.T) {
	rig := syncFixture(t)
	big := filepath.Join(rig.wt, ".handovers/big.txt")
	if err := os.WriteFile(big, []byte(strings.Repeat("a", syncLimit+1)), 0600); err != nil {
		t.Fatal(err)
	}
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nfour\n")
	res := rig.sync(t, true)
	if c, ok := conflictFor(res, ".handovers/big.txt"); !ok || !strings.Contains(c, "MiB") {
		t.Fatal(res)
	}
	if !reflect.DeepEqual(res.Outbound, []string{".handovers/page.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nfour\n")
	expect(t, rig.main, ".handovers/big.txt", "")
	if res = rig.sync(t, true); res.TransactionID != "" || len(res.Conflicts) != 1 {
		t.Fatal(res)
	}
}

// GL-154 fix pass 2 #4: folders whose names differ only in case are reported
// on a case-insensitive file system, and nothing is written for them.
func TestSyncCaseOnlyFolderNamesAreReported(t *testing.T) {
	rig := syncFixture(t)
	folded := fsFoldsCase(t, rig.main)
	put(t, rig.main, ".handovers/Docs/a.md", "a\n")
	put(t, rig.wt, ".handovers/docs/b.md", "b\n")
	res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	noPending(t, rig)
	if !folded {
		expect(t, rig.main, ".handovers/docs/b.md", "b\n")
		expect(t, rig.wt, ".handovers/Docs/a.md", "a\n")
		return
	}
	for _, p := range []string{".handovers/Docs/a.md", ".handovers/docs/b.md"} {
		if c, ok := conflictFor(res, p); !ok || !strings.Contains(c, "case") {
			t.Fatal(p, res)
		}
	}
	if got := names(t, filepath.Join(rig.main, ".handovers/Docs")); !reflect.DeepEqual(got, []string{"a.md"}) {
		t.Fatal(got)
	}
	if got := names(t, filepath.Join(rig.wt, ".handovers/docs")); !reflect.DeepEqual(got, []string{"b.md"}) {
		t.Fatal(got)
	}
	if res = rig.sync(t, true); res.TransactionID != "" || len(res.Conflicts) != 2 {
		t.Fatal(res)
	}
}

// GL-154 fix pass 2 #4: case sensitivity comes from each checkout's file
// system, not only from the shared core.ignorecase.
func TestSyncProbesEachCheckoutForCaseSensitivity(t *testing.T) {
	rig := syncFixture(t)
	if !fsFoldsCase(t, rig.main) {
		t.Skip("case-sensitive file system")
	}
	rig.repo.Git("config", "core.ignorecase", "false")
	if err := os.Rename(filepath.Join(rig.wt, ".handovers/page.md"), filepath.Join(rig.wt, ".handovers/Page.md")); err != nil {
		t.Fatal(err)
	}
	res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	noPending(t, rig)
	if c, ok := conflictFor(res, ".handovers/Page.md"); !ok || !strings.Contains(c, "case") {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
	expect(t, rig.wt, ".handovers/Page.md", "one\ntwo\nthree\n")
}

// GL-154 fix pass 2 #5: two worktrees whose folders share a name get
// different conflict copy labels, so neither receives the other's copies.
func TestSyncLabelsDifferWhenWorktreeFoldersShareAName(t *testing.T) {
	rig := syncFixture(t)
	ctx := context.Background()
	other := filepath.Join(testutil.TempDir(t), "linked")
	rig.repo.Git("worktree", "add", "-qb", "linked-b", other)
	if _, err := workspace.Init(ctx, rig.g, other); err != nil {
		t.Fatal(err)
	}
	put(t, other, ".handovers/page.md", "one\ntwo\nthree\n")
	if _, err := Change(ctx, rig.g, other, true, ".handovers"); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(ctx, rig.g, other, SyncOptions{Inbound: true}); err != nil {
		t.Fatal(err)
	}
	put(t, rig.main, ".handovers/page.md", "MAIN\n")
	put(t, rig.wt, ".handovers/page.md", "A\n")
	res := rig.sync(t, false)
	if len(res.Conflicts) != 1 || res.Conflicts[0].Copy == "" {
		t.Fatal(res)
	}
	copyPath := res.Conflicts[0].Copy
	got, err := Sync(ctx, rig.g, other, SyncOptions{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names(t, filepath.Join(other, ".handovers")) {
		if strings.Contains(n, ConflictMarker) {
			t.Fatal("the other worktree received", n, got)
		}
	}
	rig.sync(t, true)
	expect(t, rig.wt, copyPath, "A\n")
}

// GL-154 fix pass 2 #5: a file named like a conflict copy whose label no
// worktree uses is reported, not skipped without a word.
func TestSyncReportsUserFilesNamedLikeConflictCopies(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/notes.conflict-v2-1", "mine\n")
	res := rig.sync(t, true)
	if c, ok := conflictFor(res, ".handovers/notes.conflict-v2-1"); !ok || !strings.Contains(c, "conflict copy") {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/notes.conflict-v2-1", "")
}

// GL-154 fix pass 2 #5 (F5): a path under a folder that became a symbolic
// link keeps its base while the link is there, so main's deletion is not
// undone once the folder is back.
func TestSyncKeepsTheBaseOfAPathUnderASymlinkedFolder(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.main, ".handovers/sub/a.md", "a\n")
	rig.sync(t, true)
	expect(t, rig.wt, ".handovers/sub/a.md", "a\n")
	elsewhere := filepath.Join(testutil.TempDir(t), "elsewhere")
	if err := os.Rename(filepath.Join(rig.wt, ".handovers/sub"), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(rig.wt, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(rig.main, ".handovers/sub/a.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true}); err != nil {
		t.Fatal(err)
	}
	noPending(t, rig)
	if err := os.Remove(filepath.Join(rig.wt, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	put(t, rig.wt, ".handovers/sub/a.md", "a\n")
	res := rig.sync(t, true)
	expect(t, rig.main, ".handovers/sub/a.md", "")
	expect(t, rig.wt, ".handovers/sub/a.md", "")
	if len(res.Outbound) != 0 {
		t.Fatal(res)
	}
}
