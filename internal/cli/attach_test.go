package cli

import (
	"errors"
	"os"
	"os/exec"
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
	return waitForContentWithin(t, path, want, 3*time.Minute)
}

// waitForContentWithin waits up to limit until the file holds want.
func waitForContentWithin(t *testing.T, path, want string, limit time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	deadline := start.Add(limit)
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

// GL-156: an attached carrier carries a session's edits out with no wrapper
// and no hook, brings main's notes in once the worktree is idle (never at
// start: the session is live), and takes a last step when stopped.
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
	removeWorktreeRetrying(t, repo, linked)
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

// removeWorktreeRetrying removes the linked worktree. On Windows a file the
// attached carrier has open mid-step can't be deleted ("Permission denied"),
// and Git unregisters the worktree even when deleting its folder fails, so a
// second `git worktree remove` says "is not a working tree". From then on the
// leftover folder is deleted directly, retried for up to 30 seconds; the
// carrier ends once the folder is gone.
func removeWorktreeRetrying(t *testing.T, repo *testutil.Repo, linked string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		cmd := exec.Command(repo.GitPath, "worktree", "remove", "--force", linked)
		cmd.Dir = repo.Root
		cmd.Env = repo.Env
		out, err := cmd.CombinedOutput()
		if err == nil {
			return
		}
		if runtime.GOOS != "windows" || time.Now().After(deadline) {
			t.Fatalf("git worktree remove --force: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "is not a working tree") {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	for {
		err := os.RemoveAll(linked)
		if err == nil {
			if _, err = os.Stat(linked); os.IsNotExist(err) {
				return
			} else if err == nil {
				err = errors.New("the folder is still there")
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("deleting the unregistered worktree %s: %v", linked, err)
		}
		time.Sleep(500 * time.Millisecond)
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

// staleWrite plays a session that read a note before and writes it back from
// that copy with a line added, as an agent's file editing tool does.
func staleWrite(t *testing.T, root, name, read string) {
	t.Helper()
	writeFixture(t, root, name, read+"agent line\n")
}

// GL-156: attach must not sync into a live session when it starts. Main's
// edit made before the start stays in main after the session writes the
// note back from the copy it read earlier.
func TestAttachStartKeepsMainsEditFromAStaleWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping by signal is POSIX")
	}
	t.Parallel()
	repo, linked := carrierFixture(t)
	read := readFixture(t, linked, ".handovers/page.md")
	writeFixture(t, repo.Root, ".handovers/page.md", read+"main edit\n")
	writeFixture(t, linked, ".handovers/started.md", "started\n")
	cmd, _, diagnostic := startCLI(t, linked, "run", "--attach", "--interval", "1m")
	// The worktree's new note reaches main in the start step.
	waitForContent(t, filepath.Join(repo.Root, ".handovers", "started.md"), "started")
	if got := readFixture(t, linked, ".handovers/page.md"); strings.Contains(got, "main edit") {
		t.Fatalf("the start step synced into the live worktree: %q", got)
	}
	staleWrite(t, linked, ".handovers/page.md", read)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("attach: %v: %s", err, diagnostic)
	}
	successful(t, linked, "sync")
	if got := readFixture(t, repo.Root, ".handovers/page.md"); !strings.Contains(got, "main edit") {
		t.Fatalf("main lost its edit: %q\n%s", got, diagnostic)
	}
}

// GL-156: attach must not sync into a live session when it stops. Main's
// edit made during the session stays in main after the session writes the
// note back from the copy it read before the stop.
func TestAttachStopKeepsMainsEditFromAStaleWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping by signal is POSIX")
	}
	t.Parallel()
	repo, linked := carrierFixture(t)
	writeFixture(t, linked, ".handovers/started.md", "started\n")
	cmd, _, diagnostic := startCLI(t, linked, "run", "--attach", "--interval", "1m")
	waitForContent(t, filepath.Join(repo.Root, ".handovers", "started.md"), "started")
	read := readFixture(t, linked, ".handovers/page.md")
	writeFixture(t, repo.Root, ".handovers/page.md", read+"main edit\n")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("attach: %v: %s", err, diagnostic)
	}
	if got := readFixture(t, linked, ".handovers/page.md"); strings.Contains(got, "main edit") {
		t.Fatalf("the stop step synced into the live worktree: %q", got)
	}
	staleWrite(t, linked, ".handovers/page.md", read)
	successful(t, linked, "sync")
	if got := readFixture(t, repo.Root, ".handovers/page.md"); !strings.Contains(got, "main edit") {
		t.Fatalf("main lost its edit: %q\n%s", got, diagnostic)
	}
}

// GL-156: a path sync holds on every pass (here a file named like a conflict
// copy no worktree's label matches) is not activity, so main's later notes
// still reach a quiet worktree.
func TestAttachIdleSyncInPastAHeldPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping by signal is POSIX")
	}
	t.Parallel()
	repo, linked := carrierFixture(t)
	writeFixture(t, linked, ".handovers/old.md.conflict-nobody-1", "stray\n")
	writeFixture(t, linked, ".handovers/started.md", "started\n")
	cmd, _, diagnostic := startCLI(t, linked, "run", "--attach", "--interval", "1s")
	// Main's note comes after the start step, which carried started.md.
	waitForContent(t, filepath.Join(repo.Root, ".handovers", "started.md"), "started")
	writeFixture(t, repo.Root, ".handovers/later.md", "later\n")
	waitForContentWithin(t, filepath.Join(linked, ".handovers", "later.md"), "later", time.Minute)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("attach: %v: %s", err, diagnostic)
	}
}

// GL-156: the same checkout named twice is carried once, and a checkout
// another carrier holds is skipped with a warning while the others are
// carried.
func TestAttachDuplicateAndBusyCheckouts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping by signal is POSIX")
	}
	t.Parallel()
	repo, linked := carrierFixture(t)
	dir := testutil.TempDir(t)
	ready, stop := filepath.Join(dir, "ready"), filepath.Join(dir, "stop")
	holder, _, holderDiagnostic := startCLI(t, repo.Root, append([]string{"run", "--interval", "1h"}, agentCommand("touch:"+ready, "waitfor:"+stop+"=")...)...)
	waitForFile(t, ready)
	// Standard error goes to a file, so the test can wait for the start-up
	// warning, printed once every checkout was tried.
	stderr := filepath.Join(dir, "stderr")
	errFile, err := os.Create(stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()
	cmd := exec.Command(testBinary, "-test.run=^TestCLIChild$", "-test.timeout=10m")
	cmd.Dir, cmd.Env, cmd.Stderr = linked, childEnv(t, []string{"run", "--attach", "--interval", "1s", ".", linked, repo.Root}), errFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	waitForContentWithin(t, stderr, "warning: not attached to "+repo.Root, time.Minute)
	writeFixture(t, linked, ".handovers/to-main.md", "worktree note\n")
	waitForContentWithin(t, filepath.Join(repo.Root, ".handovers", "to-main.md"), "worktree note", time.Minute)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitErr := cmd.Wait()
	diagnostic, _ := os.ReadFile(stderr)
	if waitErr != nil {
		t.Fatalf("attach: %v: %s", waitErr, diagnostic)
	}
	if n := strings.Count(string(diagnostic), "git local run: carried "); n != 1 || !strings.Contains(string(diagnostic), "another carrier") {
		t.Fatalf("want one report for the worktree named twice and a warning for the busy checkout:\n%s", diagnostic)
	}
	writeFixture(t, dir, "stop", "")
	if err := holder.Wait(); err != nil {
		t.Fatalf("holder: %v: %s", err, holderDiagnostic)
	}
}
