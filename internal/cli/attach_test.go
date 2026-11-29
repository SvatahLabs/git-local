package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SvatahLabs/git-local/internal/testutil"
)

// waitForContent waits until the file holds want.
func waitForContent(t *testing.T, path, want string) time.Duration {
	t.Helper()
	start := time.Now()
	deadline := start.Add(3 * time.Minute)
	for {
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), want) {
			return time.Since(start)
		}
		if time.Now().After(deadline) {
			data, _ := os.ReadFile(path)
			t.Fatalf("%s never held %q: %q", path, want, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// GL-156: an attached carrier brings main's notes in at start, carries a
// session's edits out with no wrapper and no hook, brings main's later
// changes in once the worktree is idle, and takes a last step when stopped.
func TestAttachCarriesASessionItDidNotStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping by signal is POSIX; TestAttachEndsWhenTheWorktreeIsRemoved covers Windows")
	}
	t.Parallel()
	repo, linked := carrierFixture(t)
	writeFixture(t, repo.Root, ".handovers/from-main.md", "main note\n")
	cmd, _, diagnostic := startCLI(t, linked, "run", "--attach", "--interval", "1s", "--writer", "attach-test")
	waitForContent(t, filepath.Join(linked, ".handovers", "from-main.md"), "main note")

	writeFixture(t, linked, ".handovers/page.md", "one\nsession edit\n")
	waitForContent(t, filepath.Join(repo.Root, ".handovers", "page.md"), "session edit")
	writeFixture(t, repo.Root, ".handovers/later.md", "later\n")
	waitForContent(t, filepath.Join(linked, ".handovers", "later.md"), "later")
	writeFixture(t, linked, ".handovers/last.md", "last\n")

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("attach: %v: %s", err, diagnostic)
	}
	for _, want := range []string{"from main: .handovers/from-main.md", "to main: .handovers/page.md", "from main: .handovers/later.md", "; detached.", "report: "} {
		if !strings.Contains(diagnostic.String(), want) {
			t.Fatalf("report lacks %q:\n%s", want, diagnostic)
		}
	}
	if got := readFixture(t, repo.Root, ".handovers/last.md"); got != "last\n" {
		t.Fatalf("no last step after the stop: %q", got)
	}
	if out := successful(t, repo.Root, "log", "--provenance", "--writer", "attach-test"); !strings.Contains(out, ".handovers/page.md") {
		t.Fatalf("main has no snapshot by the attached carrier:\n%s", out)
	}
}

// GL-156: attached to a worktree that is removed, the carrier saves its
// report and ends by itself.
func TestAttachEndsWhenTheWorktreeIsRemoved(t *testing.T) {
	t.Parallel()
	repo, linked := carrierFixture(t)
	writeFixture(t, repo.Root, ".handovers/from-main.md", "main note\n")
	cmd, out, diagnostic := startCLI(t, repo.Root, "--json", "run", "--attach", "--interval", "1s", linked)
	waitForContent(t, filepath.Join(linked, ".handovers", "from-main.md"), "main note")
	// A note carried to main comes from a tick, so the start step is over.
	writeFixture(t, linked, ".handovers/to-main.md", "worktree note\n")
	waitForContent(t, filepath.Join(repo.Root, ".handovers", "to-main.md"), "worktree note")
	repo.Git("worktree", "remove", "--force", linked)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("attach: %v: %s%s", err, out, diagnostic)
		}
	case <-time.After(3 * time.Minute):
		t.Fatal("the attached carrier didn't end after its worktree was removed")
	}
	report := runReports(t, out.String())[0]
	if report["worktreeRemoved"] != true || report["mode"] != "attach" {
		t.Fatalf("%v", report)
	}
	if path, _ := report["reportPath"].(string); path == "" {
		t.Fatalf("no saved report: %v", report)
	} else if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// GL-156: while attached, no other carrier may hold the workspace.
func TestAttachRefusesASecondCarrier(t *testing.T) {
	t.Parallel()
	repo, linked := carrierFixture(t)
	other := filepath.Join(testutil.TempDir(t), "ready")
	writeFixture(t, repo.Root, ".handovers/started.md", "started\n")
	_, _, _ = startCLI(t, linked, "run", "--attach", "--interval", "1s")
	// The attached carrier takes the lock before its first sync, so main's
	// note in the worktree means it holds the workspace.
	waitForContent(t, filepath.Join(linked, ".handovers", "started.md"), "started")
	if code, _, diagnostic := callCLI(t, linked, append([]string{"run"}, agentCommand("touch:"+other)...)...); code != 3 || !strings.Contains(diagnostic, "another carrier") {
		t.Fatalf("second run: exit %d: %s", code, diagnostic)
	}
	if _, err := os.Stat(other); err == nil {
		t.Fatal("a second carrier started its command")
	}
	if code, _, diagnostic := callCLI(t, linked, "run", "--attach"); code != 3 || !strings.Contains(diagnostic, "another carrier") {
		t.Fatalf("second attach: exit %d: %s", code, diagnostic)
	}
}
