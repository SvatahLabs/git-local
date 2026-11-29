package contextsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/configtx"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/history"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/seed"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

var ctx = context.Background()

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

func expect(t *testing.T, root, p, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, p))
	if want == "" {
		if !os.IsNotExist(err) {
			t.Fatalf("%s exists: %q %v", p, data, err)
		}
		return
	}
	if err != nil || string(data) != want {
		t.Fatalf("%s = %q %v, want %q", p, data, err, want)
	}
}

// mainRepo selects .handovers (mirrored), ledger (main-only) and notes
// (per-worktree) in an initialized main checkout with one snapshot.
func mainRepo(t *testing.T) (*testutil.Repo, *gitexec.Runner) {
	t.Helper()
	repo := testutil.New(t)
	repo.Commit()
	g, err := gitexec.New(repo.RunnerEnv())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	if _, err = workspace.Init(ctx, g, repo.Root); err != nil {
		t.Fatal(err)
	}
	put(t, repo.Root, ".handovers/page.md", "one\ntwo\nthree\n")
	put(t, repo.Root, ".handovers/same.md", "same\n")
	put(t, repo.Root, "ledger/rows.md", "row1\n")
	put(t, repo.Root, "notes/n.md", "n\n")
	if _, err = configtx.Change(ctx, g, repo.Root, true, ".handovers", "ledger", "notes"); err != nil {
		t.Fatal(err)
	}
	for p, role := range map[string]string{".handovers": roles.Mirrored, "ledger": roles.MainOnly} {
		if _, err = configtx.SetRole(ctx, g, repo.Root, p, role); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = history.Commit(ctx, g, repo.Root, "seed"); err != nil {
		t.Fatal(err)
	}
	return repo, g
}

func worktree(t *testing.T, repo *testutil.Repo, name string) string {
	t.Helper()
	linked := filepath.Join(testutil.TempDir(t), name)
	repo.Git("worktree", "add", "-qb", name, linked)
	return linked
}

// S6: init --from main into a worktree that already has files under a
// mirrored path. Identical files count as seeded; a different file is merged
// against the seed snapshot by the first sync; a file only the worktree has
// is carried to main. Before GL-154 the seed refused with "destination
// already has files inside the source selection".
func TestSeedMergesIntoExistingMirroredFiles(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	put(t, linked, ".handovers/same.md", "same\n")
	put(t, linked, ".handovers/page.md", "one\ntwo\nthree\nhook copy edit\n")
	put(t, linked, ".handovers/only-wt.md", "mine\n")
	// main moves on after its snapshot
	put(t, repo.Root, ".handovers/page.md", "zero\none\ntwo\nthree\n")
	result, err := seed.Run(ctx, g, linked, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Identical, []string{".handovers/same.md"}) || !reflect.DeepEqual(result.Kept, []string{".handovers/page.md"}) {
		t.Fatal(result)
	}
	expect(t, linked, "ledger/rows.md", "row1\n")
	expect(t, linked, "notes/n.md", "n\n")
	expect(t, linked, ".handovers/page.md", "one\ntwo\nthree\nhook copy edit\n")
	synced, err := Run(ctx, g, linked, Options{Inbound: true, Snapshot: true, Writer: "agent-a"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(synced.Merged, []string{".handovers/page.md"}) || !reflect.DeepEqual(synced.Outbound, []string{".handovers/only-wt.md"}) || len(synced.Conflicts) != 0 {
		t.Fatal(synced.SyncResult)
	}
	expect(t, repo.Root, ".handovers/page.md", "zero\none\ntwo\nthree\nhook copy edit\n")
	expect(t, linked, ".handovers/page.md", "zero\none\ntwo\nthree\nhook copy edit\n")
	expect(t, repo.Root, ".handovers/only-wt.md", "mine\n")
	if synced.MainSnapshot == "" || synced.WorktreeSnapshot == "" {
		t.Fatal("sides not snapshotted", synced)
	}
	entries, err := history.LogFiltered(ctx, g, repo.Root, "", 1, history.LogFilter{})
	if err != nil || len(entries) != 1 || !strings.Contains(entries[0].Message, "sync: .handovers") || entries[0].Writer != "agent-a" {
		t.Fatalf("%+v %v", entries, err)
	}
}

// Files elsewhere in the selection still refuse, as in 1.0.0.
func TestSeedStillRefusesExistingFilesOutsideMirroredRoles(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	put(t, linked, ".handovers/same.md", "same\n")
	put(t, linked, "notes/n.md", "n\n")
	if _, err := seed.Run(ctx, g, linked, "main", nil); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "destination already has files inside the source selection") {
		t.Fatal(err)
	}
}

func TestMainOnlyWritesAreListedNeverCopied(t *testing.T) {
	repo, g := mainRepo(t)
	put(t, repo.Root, "ledger/gone.md", "gone\n")
	if _, err := history.Commit(ctx, g, repo.Root, "more"); err != nil {
		t.Fatal(err)
	}
	linked := worktree(t, repo, "wt-a")
	if _, err := seed.Run(ctx, g, linked, "main", nil); err != nil {
		t.Fatal(err)
	}
	result, err := Run(ctx, g, linked, Options{Inbound: true})
	if err != nil || len(result.MainOnlyWrites) != 0 {
		t.Fatal(result, err)
	}
	put(t, linked, "ledger/rows.md", "row1\nrow from wt\n")
	put(t, linked, "ledger/new.md", "new\n")
	if err = os.Remove(filepath.Join(linked, "ledger/gone.md")); err != nil {
		t.Fatal(err)
	}
	// main moves on: a worktree file equal to the seed is not a write
	put(t, repo.Root, "ledger/gone.md", "gone\nedited in main\n")
	put(t, repo.Root, "ledger/rows.md", "row1\nrow2\n")
	put(t, linked, "ledger/rows.md", "row1\nrow from wt\n")
	result, err = Run(ctx, g, linked, Options{Inbound: true})
	want := []MainOnlyWrite{{"ledger/gone.md", "deleted"}, {"ledger/new.md", "added"}, {"ledger/rows.md", "modified"}}
	if err != nil || !reflect.DeepEqual(result.MainOnlyWrites, want) {
		t.Fatal(result.MainOnlyWrites, err)
	}
	expect(t, repo.Root, "ledger/new.md", "")
	expect(t, repo.Root, "ledger/rows.md", "row1\nrow2\n")
	expect(t, repo.Root, "ledger/gone.md", "gone\nedited in main\n")
}

func TestPerWorktreePathsAreNotCarried(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	if _, err := seed.Run(ctx, g, linked, "main", nil); err != nil {
		t.Fatal(err)
	}
	put(t, linked, "notes/n.md", "changed\n")
	if _, err := Run(ctx, g, linked, Options{Inbound: true}); err != nil {
		t.Fatal(err)
	}
	expect(t, repo.Root, "notes/n.md", "n\n")
}

func TestTwoWorktreesShareMirroredPaths(t *testing.T) {
	repo, g := mainRepo(t)
	a, b := worktree(t, repo, "wt-a"), worktree(t, repo, "wt-b")
	for _, wt := range []string{a, b} {
		if _, err := seed.Run(ctx, g, wt, "main", nil); err != nil {
			t.Fatal(err)
		}
	}
	put(t, a, ".handovers/page.md", "one\ntwo\nthree\nfrom a\n")
	put(t, b, ".handovers/page.md", "one\ntwo\nthree\nfrom b\n")
	for _, wt := range []string{a, b, a, b} {
		if _, err := Run(ctx, g, wt, Options{Inbound: true, Snapshot: true}); err != nil {
			t.Fatal(err)
		}
	}
	// b synced second: its insertion comes first, as in carrier.py
	for _, root := range []string{repo.Root, a, b} {
		expect(t, root, ".handovers/page.md", "one\ntwo\nthree\nfrom b\nfrom a\n")
	}
}

func TestRunRejectsAnInvalidWriter(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	if _, err := seed.Run(ctx, g, linked, "main", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, g, linked, Options{Writer: "bad writer"}); err == nil {
		t.Fatal("invalid writer accepted")
	}
}

// GL-154 fix pass #1 (F1): a stale copy the seed kept never overwrites main.
// The seed snapshot is no common base for it: a side is carried only when it
// just adds lines to the other, and anything else is a conflict copy.
func TestSeedKeptStaleCopyNeverOverwritesMain(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	put(t, linked, ".handovers/page.md", "one\ntwo\n")  // copied before "three"
	put(t, linked, ".handovers/same.md", "rewritten\n") // diverged
	result, err := seed.Run(ctx, g, linked, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Kept, []string{".handovers/page.md", ".handovers/same.md"}) {
		t.Fatal(result)
	}
	synced, err := Run(ctx, g, linked, Options{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(synced.Inbound, []string{".handovers/page.md"}) || len(synced.Outbound) != 0 || len(synced.Conflicts) != 1 || synced.Conflicts[0].Path != ".handovers/same.md" {
		t.Fatal(synced.SyncResult)
	}
	expect(t, repo.Root, ".handovers/page.md", "one\ntwo\nthree\n")
	expect(t, linked, ".handovers/page.md", "one\ntwo\nthree\n")
	expect(t, repo.Root, ".handovers/same.md", "same\n")
	expect(t, repo.Root, synced.Conflicts[0].Copy, "rewritten\n")
}

// GL-154 fix pass 2 #1: main's edit to a kept file since the seed is merged,
// not undone because the worktree's copy happens to add lines to main's.
func TestSeedKeptFileKeepsMainsEditSinceTheSeed(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	put(t, linked, ".handovers/page.md", "one\ntwo\nthree\nfour\n")
	put(t, repo.Root, ".handovers/page.md", "one\nthree\n")
	result, err := seed.Run(ctx, g, linked, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Kept, []string{".handovers/page.md"}) {
		t.Fatal(result)
	}
	synced, err := Run(ctx, g, linked, Options{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(synced.Merged, []string{".handovers/page.md"}) || len(synced.Conflicts) != 0 {
		t.Fatal(synced.SyncResult)
	}
	expect(t, repo.Root, ".handovers/page.md", "one\nthree\nfour\n")
	expect(t, linked, ".handovers/page.md", "one\nthree\nfour\n")
}

// GL-154 fix pass 2 #2: a file the seed found identical has the seed version
// as its base even when the worktree deletes or edits it before the first
// sync, so the change is carried rather than undone.
func TestSeedIdenticalFileChangedInTheWorktreeIsCarried(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	put(t, linked, ".handovers/page.md", "one\ntwo\nthree\n")
	put(t, linked, ".handovers/same.md", "same\n")
	result, err := seed.Run(ctx, g, linked, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.Identical, []string{".handovers/page.md", ".handovers/same.md"}) {
		t.Fatal(result)
	}
	if err = os.Remove(filepath.Join(linked, ".handovers/same.md")); err != nil {
		t.Fatal(err)
	}
	put(t, linked, ".handovers/page.md", "one\nthree\n")
	synced, err := Run(ctx, g, linked, Options{Inbound: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(synced.Outbound, []string{".handovers/page.md", ".handovers/same.md"}) || len(synced.Inbound)+len(synced.Conflicts) != 0 {
		t.Fatal(synced.SyncResult)
	}
	expect(t, repo.Root, ".handovers/same.md", "")
	expect(t, repo.Root, ".handovers/page.md", "one\nthree\n")
	if synced, err = Run(ctx, g, linked, Options{Inbound: true}); err != nil || synced.TransactionID != "" {
		t.Fatal(synced.SyncResult, err)
	}
	expect(t, linked, ".handovers/same.md", "")
}

// GL-154 fix pass (F9): a failed sync still reports empty lists, never null.
func TestRunListsAreEmptyOnError(t *testing.T) {
	repo, g := mainRepo(t)
	result, err := Run(ctx, g, repo.Root, Options{Inbound: true})
	if err == nil {
		t.Fatal("sync ran in the main checkout")
	}
	if result.Outbound == nil || result.Inbound == nil || result.Merged == nil || result.Conflicts == nil || result.Skipped == nil || result.MainOnlyWrites == nil {
		t.Fatalf("%+v", result)
	}
}

// GL-154 fix pass 3 M2, fix pass 4 M2r: a first sync without its seed
// journal could undo main's changes since the seed, so it is refused (a dry
// run only warns). A damaged journal that names another worktree doesn't
// stop this one.
func TestUnreadableSeedJournalRefusesTheFirstSync(t *testing.T) {
	repo, g := mainRepo(t)
	linked := worktree(t, repo, "wt-a")
	if _, err := seed.Run(ctx, g, linked, "main", nil); err != nil {
		t.Fatal(err)
	}
	put(t, repo.Root, ".handovers/page.md", "one\nthree\n")
	journals, err := filepath.Glob(filepath.Join(repo.Root, ".git", "gitlocal", "transactions", "completed", "seed-*.json"))
	if err != nil || len(journals) != 1 {
		t.Fatal(journals, err)
	}
	data, err := os.ReadFile(journals[0])
	if err != nil {
		t.Fatal(err)
	}
	cut := strings.Index(string(data), `"workspaceId"`)
	end := strings.Index(string(data[cut:]), "\n")
	if cut < 0 || end < 0 {
		t.Fatal(string(data))
	}
	if err = os.WriteFile(journals[0], data[:cut+end+1], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Run(ctx, g, linked, Options{Inbound: true}); err == nil || !strings.Contains(err.Error(), filepath.Base(journals[0])) || !strings.Contains(err.Error(), "--ignore-seed-journal") {
		t.Fatal("first sync without its seed journal ran:", err)
	}
	expect(t, repo.Root, ".handovers/page.md", "one\nthree\n")
	planned, err := Run(ctx, g, linked, Options{Inbound: true, DryRun: true})
	if err != nil || len(planned.Warnings) != 1 || !strings.Contains(planned.Warnings[0], filepath.Base(journals[0])) {
		t.Fatal(planned.Warnings, err)
	}
	expect(t, repo.Root, ".handovers/page.md", "one\nthree\n")
	// another worktree, never seeded
	other := worktree(t, repo, "wt-b")
	if _, err = workspace.Init(ctx, g, other); err != nil {
		t.Fatal(err)
	}
	put(t, other, ".handovers/page.md", "one\nthree\n")
	put(t, other, ".handovers/same.md", "same\n")
	if _, err = configtx.Change(ctx, g, other, true, ".handovers"); err != nil {
		t.Fatal(err)
	}
	if synced, err := Run(ctx, g, other, Options{Inbound: true}); err != nil || len(synced.Warnings) != 0 {
		t.Fatal(synced.Warnings, err)
	}
}
