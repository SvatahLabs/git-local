package configtx

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/testutil"
)

// linkFolder replaces the folder rel under root with a symbolic link to a
// folder elsewhere, and returns that folder.
func linkFolder(t *testing.T, root, rel string) string {
	t.Helper()
	real := filepath.Join(testutil.TempDir(t), "real")
	move(t, filepath.Join(root, rel), real)
	if err := os.Symlink(real, filepath.Join(root, rel)); err != nil {
		t.Fatal(err)
	}
	return real
}

func unlinkFolder(t *testing.T, root, rel, real string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, rel)); err != nil {
		t.Fatal(err)
	}
	move(t, real, filepath.Join(root, rel))
}

// GL-154 fix pass 4 #1 (B3r, scenario 2): a held kept file the worktree
// moves away while main's folder is a symbolic link is in neither listing;
// its seed version is still kept, so main's edit since the seed is merged.
func TestSyncKeepsTheSeedVersionOfAHeldFileMissingFromTheWorktree(t *testing.T) {
	const p = ".handovers/sub/k.md"
	rig := seedRig(t)
	put(t, rig.main, p, "a\nc\n")
	put(t, rig.wt, p, "a\nb\nc\nd\n")
	real := linkFolder(t, rig.main, ".handovers/sub")
	firstSync(t, rig, true, map[string]string{p: "a\nb\nc\n"})
	away := filepath.Join(testutil.TempDir(t), "k.md")
	move(t, filepath.Join(rig.wt, p), away)
	if res := rig.sync(t, true); len(res.Outbound)+len(res.Inbound)+len(res.Merged) != 0 {
		t.Fatal("hidden path carried", res)
	}
	move(t, away, filepath.Join(rig.wt, p))
	unlinkFolder(t, rig.main, ".handovers/sub", real)
	res := rig.sync(t, true)
	if !reflect.DeepEqual(res.Merged, []string{p}) || len(res.Outbound) != 0 {
		t.Fatal("main's edit since the seed was not merged", res)
	}
	expect(t, rig.main, p, "a\nc\nd\n")
	expect(t, rig.wt, p, "a\nc\nd\n")
}

// GL-154 fix pass 4 #1 (B3r, scenario 1): main deletes a held kept file while
// the worktree's folder is a symbolic link; the seed version is kept, so the
// deletion meets the worktree's copy as a conflict, not a plain "to main".
func TestSyncKeepsTheSeedVersionOfAHeldFileMainDeleted(t *testing.T) {
	const p = ".handovers/sub/k.md"
	rig := seedRig(t)
	put(t, rig.main, p, "a\nb\nc\n")
	put(t, rig.wt, p, "a\nb\nc\nd\n")
	real := linkFolder(t, rig.wt, ".handovers/sub")
	firstSync(t, rig, true, map[string]string{p: "a\nb\nc\n"})
	if err := os.Remove(filepath.Join(rig.main, p)); err != nil {
		t.Fatal(err)
	}
	if res := rig.sync(t, true); len(res.Outbound)+len(res.Inbound) != 0 {
		t.Fatal("hidden path carried", res)
	}
	unlinkFolder(t, rig.wt, ".handovers/sub", real)
	res := rig.sync(t, true)
	if len(res.Outbound) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0].Path != p || res.Conflicts[0].Copy == "" {
		t.Fatal("main's deletion was undone", res)
	}
	expect(t, rig.main, p, "")
	expect(t, rig.main, res.Conflicts[0].Copy, "a\nb\nc\nd\n")
}

// GL-154 fix pass 4 #1: once both sides really delete a held kept file, its
// seed version is dropped, and a file added there later is a plain add.
func TestSyncDropsTheSeedVersionOnceBothSidesDeleteTheFile(t *testing.T) {
	const p = ".handovers/sub/k.md"
	rig := seedRig(t)
	put(t, rig.main, p, "a\nc\n")
	put(t, rig.wt, p, "a\nb\nc\nd\n")
	real := linkFolder(t, rig.main, ".handovers/sub")
	firstSync(t, rig, true, map[string]string{p: "a\nb\nc\n"})
	for _, f := range []string{filepath.Join(rig.wt, p), filepath.Join(real, "k.md")} {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	unlinkFolder(t, rig.main, ".handovers/sub", real)
	rig.sync(t, true)
	state, err := os.ReadFile(filepath.Join(rig.w.Common, "gitlocal", syncStatePath(rig.w.WorkspaceID)))
	if err != nil || strings.Contains(string(state), p) {
		t.Fatalf("seed version kept after both sides deleted the file: %s %v", state, err)
	}
	put(t, rig.wt, p, "new\n")
	if res := rig.sync(t, true); !reflect.DeepEqual(res.Outbound, []string{p}) || len(res.Conflicts) != 0 {
		t.Fatal(res)
	}
	expect(t, rig.main, p, "new\n")
}
