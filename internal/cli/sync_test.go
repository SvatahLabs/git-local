package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/testutil"
)

func writeFixture(t *testing.T, root, name, content string) {
	t.Helper()
	full := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// GL-154: init --from main merges into existing mirrored files (S6), then
// sync carries changes both ways, reports a conflict and a main-only write,
// and refuses from the main checkout.
func TestSyncCommands(t *testing.T) {
	t.Parallel()
	repo := testutil.New(t)
	repo.Commit()
	home := filepath.Join(repo.Root, "fixture-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	isolateHome(t, home)
	successful(t, repo.Root, "init")
	writeFixture(t, repo.Root, ".handovers/page.md", "one\ntwo\n")
	writeFixture(t, repo.Root, ".handovers/same.md", "same\n")
	writeFixture(t, repo.Root, "ledger.md", "row\n")
	successful(t, repo.Root, "track", ".handovers", "ledger.md")
	successful(t, repo.Root, "role", "set", ".handovers", "mirrored")
	successful(t, repo.Root, "role", "set", "ledger.md", "main-only")
	successful(t, repo.Root, "commit", "-m", "seed")

	linked := filepath.Join(testutil.TempDir(t), "wt-a")
	repo.Git("worktree", "add", "-qb", "wt-a", linked)
	writeFixture(t, linked, ".handovers/same.md", "same\n")
	writeFixture(t, linked, ".handovers/page.md", "one\ntwo\nfrom wt\n")
	out := successful(t, linked, "init", "--from", "main")
	if !strings.Contains(out, "1 files under mirrored paths were already identical.") || !strings.Contains(out, "to main: .handovers/page.md") {
		t.Fatal(out)
	}
	if got := readFixture(t, repo.Root, ".handovers/page.md"); got != "one\ntwo\nfrom wt\n" {
		t.Fatalf("%q", got)
	}
	if out = successful(t, linked, "sync"); !strings.Contains(out, "Mirrored paths are in step.") {
		t.Fatal(out)
	}
	if out = successful(t, linked, "sync", "--json"); !strings.Contains(strings.ReplaceAll(out, " ", ""), `"conflicts":[]`) {
		t.Fatalf("a sync with nothing to do reports null lists: %s", out)
	}

	writeFixture(t, repo.Root, ".handovers/page.md", "zero\none\ntwo\nfrom wt\n")
	writeFixture(t, linked, ".handovers/new.md", "new\n")
	if out = successful(t, linked, "sync", "--outbound-only"); !strings.Contains(out, "to main: .handovers/new.md") || strings.Contains(out, "from main") {
		t.Fatal(out)
	}
	if got := readFixture(t, linked, ".handovers/page.md"); got != "one\ntwo\nfrom wt\n" {
		t.Fatalf("outbound-only rewrote the worktree: %q", got)
	}
	if out = successful(t, linked, "sync", "--dry-run"); !strings.Contains(out, "from main: .handovers/page.md") {
		t.Fatal(out)
	}
	if got := readFixture(t, linked, ".handovers/page.md"); got != "one\ntwo\nfrom wt\n" {
		t.Fatalf("dry run wrote: %q", got)
	}
	if out = successful(t, linked, "sync"); !strings.Contains(out, "from main: .handovers/page.md") {
		t.Fatal(out)
	}

	writeFixture(t, repo.Root, ".handovers/page.md", "ZERO\none\ntwo\nfrom wt\n")
	writeFixture(t, linked, ".handovers/page.md", "zero!\none\ntwo\nfrom wt\n")
	writeFixture(t, linked, "ledger.md", "row\nfrom wt\n")
	var result struct {
		Data struct {
			TransactionID string `json:"transactionId"`
			Conflicts     []struct {
				Path, Copy string
			} `json:"conflicts"`
			MainOnlyWrites []struct {
				Path, Change string
			} `json:"mainOnlyWrites"`
			MainSnapshot string `json:"mainSnapshot"`
		} `json:"data"`
	}
	out = successful(t, linked, "sync", "--json", "--writer", "agent-a")
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Data.TransactionID == "" || len(result.Data.Conflicts) != 1 ||
		result.Data.Conflicts[0].Copy != ".handovers/page.md.conflict-wt-a-1" || len(result.Data.MainOnlyWrites) != 1 ||
		result.Data.MainOnlyWrites[0].Path != "ledger.md" || result.Data.MainSnapshot == "" {
		t.Fatal(out, err)
	}
	for _, root := range []string{repo.Root, linked} {
		if got := readFixture(t, root, ".handovers/page.md.conflict-wt-a-1"); got != "zero!\none\ntwo\nfrom wt\n" {
			t.Fatalf("%s: %q", root, got)
		}
	}
	if got := readFixture(t, repo.Root, ".handovers/page.md"); got != "ZERO\none\ntwo\nfrom wt\n" {
		t.Fatalf("main lost its version: %q", got)
	}
	if got := readFixture(t, repo.Root, "ledger.md"); got != "row\n" {
		t.Fatalf("main-only write carried: %q", got)
	}
	if out = successful(t, repo.Root, "log", "--writer", "agent-a", "--json"); !strings.Contains(out, "sync: .handovers") {
		t.Fatal(out)
	}
	// GL-154 fix pass 2 #5: after an --outbound-only conflict the copy is in
	// the main checkout only, and the output says so.
	writeFixture(t, repo.Root, ".handovers/page.md", "P\n")
	writeFixture(t, linked, ".handovers/page.md", "Q\n")
	if out = successful(t, linked, "sync", "--outbound-only"); !strings.Contains(out, "this worktree's is in the main checkout as .handovers/page.md.conflict-wt-a-2") {
		t.Fatal(out)
	}
	if code, _, diagnostic := callCLI(t, repo.Root, "sync"); code == 0 || !strings.Contains(diagnostic, "linked worktree") {
		t.Fatal(code, diagnostic)
	}
	if code, _, _ := callCLI(t, linked, "sync", "extra"); code != 2 {
		t.Fatal("an argument is not a usage error", code)
	}
}

// syncRepo is a main checkout with .handovers mirrored and snapshotted, and
// a linked worktree wt-a, not yet initialized.
func syncRepo(t *testing.T, files map[string]string) (*testutil.Repo, string) {
	t.Helper()
	repo := testutil.New(t)
	repo.Commit()
	home := filepath.Join(repo.Root, "fixture-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	isolateHome(t, home)
	successful(t, repo.Root, "init")
	for name, content := range files {
		writeFixture(t, repo.Root, name, content)
	}
	successful(t, repo.Root, "track", ".handovers")
	successful(t, repo.Root, "role", "set", ".handovers", "mirrored")
	successful(t, repo.Root, "commit", "-m", "seed")
	linked := filepath.Join(testutil.TempDir(t), "wt-a")
	repo.Git("worktree", "add", "-qb", "wt-a", linked)
	return repo, linked
}

// GL-154 fix pass 4 M2r: a first sync whose seed journal can't be read is
// refused, naming the journal and --ignore-seed-journal, which goes on.
func TestSyncRefusesAFirstSyncWithoutItsSeedJournal(t *testing.T) {
	t.Parallel()
	repo, linked := syncRepo(t, map[string]string{".handovers/page.md": "a\nb\nc\n"})
	successful(t, linked, "init", "--from", "main")
	writeFixture(t, repo.Root, ".handovers/page.md", "a\nc\n")
	journals, err := filepath.Glob(filepath.Join(repo.Root, ".git", "gitlocal", "transactions", "completed", "seed-*.json"))
	if err != nil || len(journals) != 1 {
		t.Fatal(journals, err)
	}
	if err = os.WriteFile(journals[0], nil, 0600); err != nil {
		t.Fatal(err)
	}
	code, _, msg := callCLI(t, linked, "sync")
	if code == 0 || !strings.Contains(msg, filepath.Base(journals[0])) || !strings.Contains(msg, "--ignore-seed-journal") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if got := readFixture(t, repo.Root, ".handovers/page.md"); got != "a\nc\n" {
		t.Fatalf("main's edit undone: %q", got)
	}
	successful(t, linked, "sync", "--ignore-seed-journal")
	successful(t, linked, "sync")
}

// GL-154 fix pass 4 #3: init --from main into a worktree whose mirrored
// folder is a symbolic link names the link and how to go on; after the link
// is replaced by a folder, init --from main runs again.
func TestInitFromNamesASymlinkedMirroredFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	t.Parallel()
	_, linked := syncRepo(t, map[string]string{".handovers/page.md": "one\n", ".handovers/sub/k.md": "a\nb\nc\n"})
	writeFixture(t, linked, ".handovers/sub-real/k.md", "a\nb\nc\nd\n")
	if err := os.Symlink("sub-real", filepath.Join(linked, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	code, _, msg := callCLI(t, linked, "init", "--from", "main")
	if code == 0 || !strings.Contains(msg, ".handovers/sub ") || !strings.Contains(msg, "symbolic link") || !strings.Contains(msg, "init --from") {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if err := os.Remove(filepath.Join(linked, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(linked, ".handovers/sub-real"), filepath.Join(linked, ".handovers/sub")); err != nil {
		t.Fatal(err)
	}
	successful(t, linked, "init", "--from", "main")
	if got := readFixture(t, linked, ".handovers/page.md"); got != "one\n" {
		t.Fatalf("%q", got)
	}
}
