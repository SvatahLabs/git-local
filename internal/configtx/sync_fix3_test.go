package configtx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// seedRig is syncFixture before its first sync: the worktree has no sync
// state, as right after a seed.
func seedRig(t *testing.T) syncRig {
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

// firstSync is the stateless first sync, given the seed versions of the
// files the seed kept.
func firstSync(t *testing.T, rig syncRig, inbound bool, kept map[string]string) SyncResult {
	t.Helper()
	seedKept := map[string][]byte{}
	for p, data := range kept {
		seedKept[p] = []byte(data)
	}
	res, err := Sync(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: inbound, SeedKept: seedKept})
	if err != nil {
		t.Fatal(err)
	}
	noPending(t, rig)
	return res
}

func move(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// GL-154 fix pass 3 #1 (B3): a kept file the first sync holds keeps its seed
// version until a sync settles it, so main's edit since the seed is merged,
// not undone, whatever held it.
func TestSyncHeldKeptFileKeepsItsSeedVersion(t *testing.T) {
	const S, M, W, merged = "a\nb\nc\n", "a\nc\n", "a\nb\nc\nd\n", "a\nc\nd\n"
	for _, tc := range []struct {
		name, path string
		hold, undo func(t *testing.T, rig syncRig)
	}{{
		name: "symlinked folder",
		path: ".handovers/sub/k.md",
		hold: func(t *testing.T, rig syncRig) {
			put(t, rig.main, ".handovers/sub/k.md", M)
			put(t, rig.wt, ".handovers/sub/k.md", W)
			real := filepath.Join(filepath.Dir(rig.main), "sub-real")
			move(t, filepath.Join(rig.main, ".handovers/sub"), real)
			if err := os.Symlink(real, filepath.Join(rig.main, ".handovers/sub")); err != nil {
				t.Fatal(err)
			}
		},
		undo: func(t *testing.T, rig syncRig) {
			if err := os.Remove(filepath.Join(rig.main, ".handovers/sub")); err != nil {
				t.Fatal(err)
			}
			move(t, filepath.Join(filepath.Dir(rig.main), "sub-real"), filepath.Join(rig.main, ".handovers/sub"))
		},
	}, {
		name: "case twin",
		path: ".handovers/k.md",
		hold: func(t *testing.T, rig syncRig) {
			rig.repo.Git("config", "core.ignorecase", "true")
			put(t, rig.main, ".handovers/k.md", M)
			put(t, rig.wt, ".handovers/K.md", W)
		},
		undo: func(t *testing.T, rig syncRig) {
			move(t, filepath.Join(rig.wt, ".handovers/K.md"), filepath.Join(rig.wt, ".handovers/tmp"))
			move(t, filepath.Join(rig.wt, ".handovers/tmp"), filepath.Join(rig.wt, ".handovers/k.md"))
		},
	}, {
		name: "oversized",
		path: ".handovers/k.md",
		hold: func(t *testing.T, rig syncRig) {
			put(t, rig.main, ".handovers/k.md", strings.Repeat("x\n", syncLimit/2+1))
			put(t, rig.wt, ".handovers/k.md", W)
		},
		undo: func(t *testing.T, rig syncRig) {
			put(t, rig.main, ".handovers/k.md", M)
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			rig := seedRig(t)
			tc.hold(t, rig)
			res := firstSync(t, rig, true, map[string]string{tc.path: S})
			if c, ok := conflictFor(res, tc.path); !ok || !strings.Contains(c, "Reason:") || strings.Contains(c, "Reason:}") {
				t.Fatal("first sync did not hold", res)
			}
			// A stateful sync that still holds it keeps the seed version too.
			if res = rig.sync(t, true); len(res.Conflicts) == 0 {
				t.Fatal("second sync did not hold", res)
			}
			tc.undo(t, rig)
			res = rig.sync(t, true)
			if !reflect.DeepEqual(res.Merged, []string{tc.path}) || len(res.Outbound) != 0 || len(res.Conflicts) != 0 {
				t.Fatal("main's edit since the seed was not merged", res)
			}
			expect(t, rig.main, tc.path, merged)
			expect(t, rig.wt, tc.path, merged)
			// Settled: the seed version is gone, later edits are plain.
			put(t, rig.wt, tc.path, merged+"e\n")
			if res = rig.sync(t, true); !reflect.DeepEqual(res.Outbound, []string{tc.path}) {
				t.Fatal(res)
			}
			expect(t, rig.main, tc.path, merged+"e\n")
		})
	}
}

// GL-154 fix pass 3 #1: a kept file held by an --outbound-only first sync
// keeps its seed version too.
func TestSyncOutboundOnlyKeepsAnUnsettledSeedVersion(t *testing.T) {
	rig := seedRig(t)
	put(t, rig.main, ".handovers/sub/x.md", "x\n")
	real := filepath.Join(filepath.Dir(rig.main), "sub-real")
	move(t, filepath.Join(rig.main, ".handovers/sub"), real)
	if err := os.Symlink(real, filepath.Join(rig.main, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	put(t, rig.wt, ".handovers/sub/k.md", "a\nb\nc\nd\n")
	firstSync(t, rig, false, map[string]string{".handovers/sub/k.md": "a\nb\nc\n"})
	if err := os.Remove(filepath.Join(rig.main, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	move(t, real, filepath.Join(rig.main, ".handovers/sub"))
	put(t, rig.main, ".handovers/sub/k.md", "a\nc\n")
	res := rig.sync(t, false)
	if !reflect.DeepEqual(res.Merged, []string{".handovers/sub/k.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/sub/k.md", "a\nc\nd\n")
}

// GL-154 fix pass 3 #2 (B2b): main deleted a file the seed kept (the seed
// snapshot had it, the worktree had its own copy). The worktree's copy is a
// conflict copy and main's deletion stands; nothing is lost.
func TestSyncMainDeletedKeptFileIsAConflict(t *testing.T) {
	for _, inbound := range []bool{true, false} {
		rig := seedRig(t)
		put(t, rig.wt, ".handovers/f.md", "a\nb\nX\n")
		res := firstSync(t, rig, inbound, map[string]string{".handovers/f.md": "a\nb\nc\n"})
		if len(res.Outbound) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].Path != ".handovers/f.md" || res.Conflicts[0].Copy == "" {
			t.Fatal(inbound, res)
		}
		expect(t, rig.main, ".handovers/f.md", "")
		expect(t, rig.main, res.Conflicts[0].Copy, "a\nb\nX\n")
		if inbound {
			expect(t, rig.wt, ".handovers/f.md", "")
			expect(t, rig.wt, res.Conflicts[0].Copy, "a\nb\nX\n")
		} else {
			expect(t, rig.wt, ".handovers/f.md", "a\nb\nX\n")
		}
	}
}

// GL-154 fix pass 3 #2: the worktree deleted its own copy of a kept file
// before the first sync. Main's file comes back, reported as a conflict
// rather than as a plain change from main.
func TestSyncWorktreeDeletedKeptFileIsAConflict(t *testing.T) {
	rig := seedRig(t)
	put(t, rig.main, ".handovers/f.md", "a\nb\nc\n")
	res := firstSync(t, rig, true, map[string]string{".handovers/f.md": "a\nb\nc\n"})
	if _, ok := conflictFor(res, ".handovers/f.md"); !ok || len(res.Inbound) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.main, ".handovers/f.md", "a\nb\nc\n")
	expect(t, rig.wt, ".handovers/f.md", "a\nb\nc\n")
	if res = rig.sync(t, true); res.TransactionID != "" || len(res.Conflicts) != 0 {
		t.Fatal(res)
	}
}

// GL-154 fix pass 3 L3: a file that grows past the sync limit between plan
// and apply is a file changed meanwhile: its write is skipped, not the sync.
func TestSyncFileGrownPastTheLimitDuringApplyIsSkipped(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nmain\n")
	put(t, rig.wt, ".handovers/w.md", "w\n")
	big := strings.Repeat("x\n", syncLimit/2+1)
	res, err := syncRun(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true}, func(name string) error {
		if name == "journal" {
			put(t, rig.wt, ".handovers/page.md", big)
			put(t, rig.main, ".handovers/w.md", big)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	noPending(t, rig)
	if !reflect.DeepEqual(res.Skipped, []string{".handovers/page.md", ".handovers/w.md"}) {
		t.Fatal(res)
	}
	expect(t, rig.wt, ".handovers/page.md", big)
	expect(t, rig.main, ".handovers/w.md", big)
}

// GL-154 fix pass 3 L3: a rollback refused because a file grew past the
// limit names the file.
func TestSyncRollbackNamesAFileGrownPastTheLimit(t *testing.T) {
	rig := syncFixture(t)
	put(t, rig.wt, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	res, err := syncRun(context.Background(), rig.g, rig.wt, SyncOptions{Inbound: true}, func(name string) error {
		if name == "entry" {
			return errors.New("injected interruption")
		}
		return nil
	})
	if err == nil || res.TransactionID == "" {
		t.Fatal(res, err)
	}
	put(t, rig.main, ".handovers/page.md", strings.Repeat("x\n", syncLimit/2+1))
	if _, err = recoverSync(context.Background(), rig.g, rig.wt, res.TransactionID, true, nil); err == nil || !strings.Contains(err.Error(), ".handovers/page.md") {
		t.Fatal(err)
	}
	put(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\nwt\n")
	if _, err = recoverSync(context.Background(), rig.g, rig.wt, res.TransactionID, true, nil); err != nil {
		t.Fatal(err)
	}
	expect(t, rig.main, ".handovers/page.md", "one\ntwo\nthree\n")
}

// GL-154 fix pass 3 L4: a conflict copy owed to this worktree that is over
// the sync limit is reported; it stays in main.
func TestSyncReportsAnOversizedOwedCopy(t *testing.T) {
	rig := syncFixture(t)
	owed := ".handovers/page.md" + ConflictMarker + "linked-1"
	put(t, rig.main, owed, strings.Repeat("x\n", syncLimit/2+1))
	res := rig.sync(t, true)
	if c, ok := conflictFor(res, owed); !ok || !strings.Contains(c, "MiB") {
		t.Fatal(res)
	}
	expect(t, rig.wt, owed, "")
}
