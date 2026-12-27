package configtx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A repository or worktree inside a mirrored folder used to fail every sync,
// because its .git entry can't be carried. Now only that folder is held.
func TestSyncStaysOutOfNestedRepositories(t *testing.T) {
	for _, kind := range []string{"own worktree", "clone"} {
		for _, side := range []string{"main checkout", "worktree"} {
			t.Run(kind+" in the "+side, func(t *testing.T) {
				rig := syncFixture(t)
				here, there := rig.main, rig.wt
				if side == "worktree" {
					here, there = rig.wt, rig.main
				}
				put(t, here, ".handovers/w1/synced.md", "synced while a plain folder\n")
				rig.sync(t, true)
				expect(t, there, ".handovers/w1/synced.md", "synced while a plain folder\n")
				nested := filepath.Join(here, ".handovers/w1")
				if err := os.RemoveAll(nested); err != nil {
					t.Fatal(err)
				}
				if kind == "clone" {
					rig.repo.Git("clone", "-q", rig.main, nested)
				} else {
					rig.repo.Git("worktree", "add", "-q", "--detach", nested)
				}
				put(t, here, ".handovers/w1/own.md", "belongs there\n")
				put(t, there, ".handovers/w1/new.md", "new\n")
				put(t, here, ".handovers/page.md", "changed\n")
				res := rig.sync(t, true)
				expect(t, there, ".handovers/page.md", "changed\n")
				expect(t, there, ".handovers/w1/own.md", "")
				expect(t, there, ".handovers/w1/.git", "")
				expect(t, here, ".handovers/w1/new.md", "")
				// Not taken for a deletion: the other side keeps its copy.
				expect(t, there, ".handovers/w1/synced.md", "synced while a plain folder\n")
				if len(res.Conflicts) == 0 || !strings.Contains(res.Conflicts[0].Reason, ".handovers/w1 is a Git repository or worktree in the "+side) {
					t.Fatal(res.Conflicts)
				}
			})
		}
	}
}
