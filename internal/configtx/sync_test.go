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

	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

func put(t *testing.T, root, p, content string) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, root, p string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, p))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data), true
}

func expect(t *testing.T, root, p, want string) {
	t.Helper()
	got, ok := get(t, root, p)
	if want == "" && ok {
		t.Fatalf("%s/%s exists: %q", root, p, got)
	}
	if want != "" && got != want {
		t.Fatalf("%s/%s = %q (exists %v), want %q", root, p, got, ok, want)
	}
}

type syncRig struct {
	repo     *testutil.Repo
	g        *gitexec.Runner
	main, wt string
	w        *workspace.Context
}

// syncFixture mirrors .handovers between the main checkout and a linked
// worktree "linked" that both hold page.md, synced once.
func syncFixture(t *testing.T) syncRig {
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
	rig := syncRig{repo: r, g: g, main: r.Root, wt: linked, w: lw}
	if res := rig.sync(t, true); len(res.Outbound)+len(res.Inbound)+len(res.Conflicts) != 0 {
		t.Fatal("first sync of equal files carried", res)
	}
	return rig
}

func (rig syncRig) sync(t *testing.T, inbound bool) SyncResult {
	t.Helper()
	res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: inbound})
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := Pending(context.Background(), rig.g, rig.wt); err != nil || len(pending) != 0 {
		t.Fatal("pending after sync", pending, err)
	}
	return res
}

func TestSyncOneSidedChangesEachWay(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	res := rig.sync(t, true)
	if !reflect.DeepEqual(res.Outbound, []string{".handovers/page.md"}) || !reflect.DeepEqual(res.MainPaths, []string{".handovers"}) || len(res.WorktreePaths) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	put(t, rig.main, ".handovers/page.md", "zero\none\ntwo\nthree\nwt\n")
	// Outbound only never writes into the worktree.
	if res = rig.sync(t, false); len(res.Inbound) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	res = rig.sync(t, true)
	if !reflect.DeepEqual(res.Inbound, []string{".handovers/page.md"}) || !reflect.DeepEqual(res.WorktreePaths, []string{".handovers"}) || len(res.MainPaths) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.wt, ".handovers/page.md", "zero\none\ntwo\nthree\nwt\n")
	// Nothing left to do.
	if res = rig.sync(t, true); res.TransactionID != "" {
		t.Fatal("idle sync wrote a journal", res)
	}
}

func TestSyncMergesAndUnionsInsertions(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/page.md", "ONE\ntwo\nthree\n")
	put(t, rig.main, ".handovers/page.md", "one\ntwo\nTHREE\n")
	res := rig.sync(t, true)
	if !reflect.DeepEqual(res.Merged, []string{".handovers/page.md"}) || len(res.Conflicts) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "ONE\ntwo\nTHREE\n")
	expect(t, rig.wt, ".handovers/page.md", "ONE\ntwo\nTHREE\n")
	// Both sides appended at the same place: both insertions are kept.
	put(t, rig.wt, ".handovers/page.md", "ONE\ntwo\nTHREE\nwt\n")
	put(t, rig.main, ".handovers/page.md", "ONE\ntwo\nTHREE\nmain\n")
	if res = rig.sync(t, true); len(res.Merged) != 1 || len(res.Conflicts) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "ONE\ntwo\nTHREE\nwt\nmain\n")
	expect(t, rig.wt, ".handovers/page.md", "ONE\ntwo\nTHREE\nwt\nmain\n")
	// Outbound only: main gets the merge, the worktree keeps its file until
	// an inbound sync.
	put(t, rig.wt, ".handovers/page.md", "ONE\ntwo\nTHREE\nwt\nmain\nwt2\n")
	put(t, rig.main, ".handovers/page.md", "zero\nONE\ntwo\nTHREE\nwt\nmain\n")
	rig.sync(t, false)
	expect(t, rig.main, ".handovers/page.md", "zero\nONE\ntwo\nTHREE\nwt\nmain\nwt2\n")
	expect(t, rig.wt, ".handovers/page.md", "ONE\ntwo\nTHREE\nwt\nmain\nwt2\n")
	rig.sync(t, true)
	expect(t, rig.wt, ".handovers/page.md", "zero\nONE\ntwo\nTHREE\nwt\nmain\nwt2\n")
}

func TestSyncConflictKeepsMainAndCopiesTheWorktreeVersion(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/page.md", "one\nTWO-wt\nthree\n")
	put(t, rig.main, ".handovers/page.md", "one\nTWO-main\nthree\n")
	res := rig.sync(t, true)
	want := []SyncConflict{{Path: ".handovers/page.md", Copy: ".handovers/page.md.conflict-linked-1"}}
	if !reflect.DeepEqual(res.Conflicts, want) {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "one\nTWO-main\nthree\n")
	expect(t, rig.wt, ".handovers/page.md", "one\nTWO-main\nthree\n")
	expect(t, rig.main, want[0].Copy, "one\nTWO-wt\nthree\n")
	expect(t, rig.wt, want[0].Copy, "one\nTWO-wt\nthree\n")
	// The copies are never carried, and the next clash takes the next number.
	if res = rig.sync(t, true); res.TransactionID != "" {
		t.Fatal(res)
	}
	put(t, rig.wt, ".handovers/page.md", "one\nTWO-wt2\nthree\n")
	put(t, rig.main, ".handovers/page.md", "one\nTWO-main2\nthree\n")
	if res = rig.sync(t, true); len(res.Conflicts) != 1 || res.Conflicts[0].Copy != ".handovers/page.md.conflict-linked-2" {
		t.Fatal(res)
	}
	// Outbound only: the worktree keeps its file; later worktree edits
	// merge against it rather than clash again.
	put(t, rig.wt, ".handovers/page.md", "one\nTWO-wt3\nthree\n")
	put(t, rig.main, ".handovers/page.md", "one\nTWO-main3\nthree\n")
	if res = rig.sync(t, false); len(res.Conflicts) != 1 {
		t.Fatal(res)
	}
	expect(t, rig.wt, ".handovers/page.md", "one\nTWO-wt3\nthree\n")
	put(t, rig.wt, ".handovers/page.md", "one\nTWO-wt3\nthree\nfour\n")
	if res = rig.sync(t, false); len(res.Conflicts) != 0 || len(res.Merged) != 1 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "one\nTWO-main3\nthree\nfour\n")
}

func TestSyncDeletionsAndDeleteAgainstChange(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.main, ".handovers/b.md", "b\n")
	put(t, rig.main, ".handovers/c.md", "c\n")
	rig.sync(t, true)
	expect(t, rig.wt, ".handovers/b.md", "b\n")
	// The worktree deletes: main follows.
	if err := os.Remove(filepath.Join(rig.wt, ".handovers/b.md")); err != nil {
		t.Fatal(err)
	}
	if res := rig.sync(t, true); !reflect.DeepEqual(res.Outbound, []string{".handovers/b.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/b.md", "")
	// Main deletes: the worktree follows.
	if err := os.Remove(filepath.Join(rig.main, ".handovers/c.md")); err != nil {
		t.Fatal(err)
	}
	if res := rig.sync(t, true); !reflect.DeepEqual(res.Inbound, []string{".handovers/c.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.wt, ".handovers/c.md", "")
	// Main deletes while the worktree edits: main keeps its deletion, the
	// worktree's edit goes to a conflict copy on both sides.
	if err := os.Remove(filepath.Join(rig.main, ".handovers/page.md")); err != nil {
		t.Fatal(err)
	}
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nedit\n")
	res := rig.sync(t, true)
	if len(res.Conflicts) != 1 || res.Conflicts[0].Copy == "" {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "")
	expect(t, rig.wt, ".handovers/page.md", "")
	expect(t, rig.main, res.Conflicts[0].Copy, "one\ntwo\nthree\nedit\n")
	// The worktree deletes while main edits: main keeps its edit, which comes
	// back into the worktree.
	put(t, rig.main, ".handovers/d.md", "d\n")
	rig.sync(t, true)
	put(t, rig.main, ".handovers/d.md", "d\nedit\n")
	if err := os.Remove(filepath.Join(rig.wt, ".handovers/d.md")); err != nil {
		t.Fatal(err)
	}
	res = rig.sync(t, true)
	if len(res.Conflicts) != 1 || res.Conflicts[0].Copy != "" {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/d.md", "d\nedit\n")
	expect(t, rig.wt, ".handovers/d.md", "d\nedit\n")
}

func TestSyncRenameAndNestedFolders(t *testing.T) {
	rig := syncFixture(t)
	if err := os.Rename(filepath.Join(rig.wt, ".handovers/page.md"), filepath.Join(rig.wt, ".handovers/renamed.md")); err != nil {
		t.Fatal(err)
	}
	put(t, rig.wt, ".handovers/archive/2026/old.md", "old\n")
	res := rig.sync(t, true)
	if !reflect.DeepEqual(res.Outbound, []string{".handovers/archive/2026/old.md", ".handovers/page.md", ".handovers/renamed.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/page.md", "")
	expect(t, rig.main, ".handovers/renamed.md", "one\ntwo\nthree\n")
	expect(t, rig.main, ".handovers/archive/2026/old.md", "old\n")
	// A nested folder from main, and a nested deletion.
	put(t, rig.main, ".handovers/archive/2027/new.md", "new\n")
	if err := os.Remove(filepath.Join(rig.main, ".handovers/archive/2026/old.md")); err != nil {
		t.Fatal(err)
	}
	rig.sync(t, true)
	expect(t, rig.wt, ".handovers/archive/2027/new.md", "new\n")
	expect(t, rig.wt, ".handovers/archive/2026/old.md", "")
}

func TestSyncRefusals(t *testing.T) {
	rig := syncFixture(t)
	ctx := context.Background()
	if _, err := Sync(ctx, rig.g, rig.main, SyncOptions{Inbound: true}); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "linked worktree") {
		t.Fatal("sync ran in the main checkout", err)
	}
	if _, err := Change(ctx, rig.g, rig.wt, false, ".handovers"); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(ctx, rig.g, rig.wt, SyncOptions{Inbound: true}); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "not selected in this worktree") {
		t.Fatal(err)
	}
}

func TestSyncWithoutRolesChangesNothing(t *testing.T) {
	rig := syncFixture(t)
	ctx := context.Background()
	if _, err := ClearRole(ctx, rig.g, rig.main, ".handovers"); err != nil {
		t.Fatal(err)
	}
	put(t, rig.wt, ".handovers/page.md", "changed\n")
	res, err := Sync(ctx, rig.g, rig.wt, SyncOptions{Inbound: true})
	if err != nil || len(res.Outbound) != 0 {
		t.Fatal(res, err)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
}

func TestSyncDryRunWritesNothing(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	put(t, rig.main, ".handovers/new.md", "new\n")
	res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true, DryRun: true})
	if err != nil || len(res.Outbound) != 1 || len(res.Inbound) != 1 || res.TransactionID != "" {
		t.Fatal(res, err)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
	expect(t, rig.wt, ".handovers/new.md", "")
}

func TestSyncSkipsAWorktreeFileChangedDuringTheSync(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nmain\n")
	res, err := syncRun(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true}, func(name string) error {
		if name == "before-entry" {
			// the agent writes between the plan and the write
			put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nagent\n")
		}
		return nil
	})
	if err != nil || !reflect.DeepEqual(res.Skipped, []string{".handovers/page.md"}) {
		t.Fatal(res, err)
	}
	expect(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nagent\n")
	// The next sync merges the agent's edit with main's.
	rig.sync(t, true)
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nagent\nmain\n")
	expect(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nagent\nmain\n")
}

func TestSyncRecoversAnInterruptedSyncBothWays(t *testing.T) {
	stages := []string{"journal", "before-entry", "write", "entry", "before-state", "state", "committed", "before-archive", "archived"}
	for _, stage := range stages {
		for _, rollback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-rollback-%v", stage, rollback), func(t *testing.T) {
				rig := syncFixture(t)
				ctx := context.Background()
				put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
				put(t, rig.wt, ".handovers/nested/new.md", "new\n")
				put(t, rig.main, ".handovers/main.md", "main\n")
				hits := 0
				res, err := syncRun(ctx, rig.g, rig.wt, SyncOptions{Inbound: true}, func(name string) error {
					if name == stage {
						hits++
						if hits == 2 || stage == "journal" || stage == "before-state" || stage == "state" || stage == "committed" || stage == "before-archive" || stage == "archived" {
							return errors.New("stop at " + name)
						}
					}
					return nil
				})
				if err == nil || res.TransactionID == "" || !strings.Contains(err.Error(), "git local recover "+res.TransactionID) {
					t.Fatal("fault missed", res, err)
				}
				committed := stage == "committed" || stage == "before-archive" || stage == "archived"
				if !committed || stage == "archived" {
					// Other changes wait for the recovery.
					if stage != "archived" {
						if _, e := Change(ctx, rig.g, rig.wt, false, ".handovers"); e == nil {
							t.Fatal("selection change ran while a sync is pending")
						}
					}
				}
				kind, err := TransactionKind(ctx, rig.g, rig.main, res.TransactionID)
				if err != nil || kind != "sync" {
					t.Fatal(kind, err)
				}
				// Recovery runs from the main checkout too.
				_, err = RecoverSync(ctx, rig.g, rig.main, res.TransactionID, rollback)
				if committed && rollback && stage != "archived" {
					if err == nil {
						t.Fatal("committed sync rolled back")
					}
					rollback = false
					_, err = RecoverSync(ctx, rig.g, rig.main, res.TransactionID, false)
				}
				if stage == "archived" && rollback {
					if err == nil {
						t.Fatal("archived sync rolled back")
					}
					rollback, err = false, nil
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err = RecoverSync(ctx, rig.g, rig.main, res.TransactionID, rollback); err != nil {
					t.Fatal("recovery not idempotent", err)
				}
				if rollback {
					expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
					expect(t, rig.main, ".handovers/nested/new.md", "")
					expect(t, rig.wt, ".handovers/main.md", "")
				} else {
					expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
					expect(t, rig.main, ".handovers/nested/new.md", "new\n")
					expect(t, rig.wt, ".handovers/main.md", "main\n")
				}
				expect(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
				if pending, err := Pending(ctx, rig.g, rig.main); err != nil || len(pending) != 0 {
					t.Fatal(pending, err)
				}
				// Either way the next sync finishes the work.
				rig.sync(t, true)
				expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
				expect(t, rig.main, ".handovers/nested/new.md", "new\n")
				expect(t, rig.wt, ".handovers/main.md", "main\n")
				if res := rig.sync(t, true); res.TransactionID != "" {
					t.Fatal("sync not idle after recovery", res)
				}
			})
		}
	}
}

func TestSyncJournalCanBeAbandoned(t *testing.T) {
	rig := syncFixture(t)
	ctx := context.Background()
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	res, err := syncRun(ctx, rig.g, rig.wt, SyncOptions{Inbound: true}, func(name string) error {
		if name == "journal" {
			return errors.New("stop")
		}
		return nil
	})
	if err == nil {
		t.Fatal("fault missed")
	}
	pending, err := PendingJournals(ctx, rig.g, rig.main)
	if err != nil || len(pending) != 1 || pending[0].Kind != "sync" {
		t.Fatal(pending, err)
	}
	if action, _ := pending[0].Next(); !strings.Contains(action, "git local recover "+res.TransactionID+" --resume or --rollback") {
		t.Fatal(action)
	}
	abandoned, err := Abandon(ctx, rig.g, rig.main, res.TransactionID)
	if err != nil || abandoned.Kind != "sync" {
		t.Fatal(abandoned, err)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
	rig.sync(t, true)
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
}
