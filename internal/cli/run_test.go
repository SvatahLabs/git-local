package cli

import (
	"bytes"
	"encoding/json"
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

// carrierFixture is a main checkout with .handovers mirrored and ledger.md
// main-only, and a linked worktree seeded from it.
func carrierFixture(t *testing.T) (*testutil.Repo, string) {
	t.Helper()
	repo := testutil.New(t)
	repo.Commit()
	home := filepath.Join(repo.Root, "fixture-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	isolateHome(t, home)
	successful(t, repo.Root, "init")
	writeFixture(t, repo.Root, ".handovers/page.md", "one\n")
	writeFixture(t, repo.Root, "ledger.md", "row\n")
	successful(t, repo.Root, "track", ".handovers", "ledger.md")
	successful(t, repo.Root, "role", "set", ".handovers", "mirrored")
	successful(t, repo.Root, "role", "set", "ledger.md", "main-only")
	successful(t, repo.Root, "commit", "-m", "seed")
	linked := filepath.Join(testutil.TempDir(t), "wt-run")
	repo.Git("worktree", "add", "-qb", "wt-run", linked)
	successful(t, linked, "init", "--from", "main")
	return repo, linked
}

// startCLI starts a command the way callCLI runs one, without waiting.
func startCLI(t *testing.T, cwd string, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(testBinary, "-test.run=^TestCLIChild$", "-test.timeout=10m")
	cmd.Dir = cwd
	cmd.Env = childEnv(t, args)
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	return cmd, &out, &diagnostic
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func runReports(t *testing.T, out string) []map[string]any {
	t.Helper()
	var envelope struct {
		Data struct {
			Reports []map[string]any `json:"reports"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil || len(envelope.Data.Reports) == 0 {
		t.Fatalf("no run report: %v\n%s", err, out)
	}
	return envelope.Data.Reports
}

// GL-155: main's changes reach the worktree before the command starts; the
// worktree's reach main while it runs (every interval) and a main-only write
// is reported, never carried; git local exits with the command's status.
func TestRunCarriesWhileTheCommandRuns(t *testing.T) {
	t.Parallel()
	repo, linked := carrierFixture(t)
	writeFixture(t, repo.Root, ".handovers/from-main.md", "main note\n")
	args := append([]string{"run", "--interval", "1s", "--writer", "carrier-test"}, agentCommand(
		"expect:.handovers/from-main.md=main note",
		"append:.handovers/page.md=agent line",
		"waitfor:"+filepath.Join(repo.Root, ".handovers", "page.md")+"=agent line",
		"append:ledger.md=agent row",
		"exit:3")...)
	code, _, diagnostic := callCLI(t, linked, args...)
	if code != 3 {
		t.Fatalf("exit %d, want the command's 3: %s", code, diagnostic)
	}
	for _, want := range []string{"git local run: carried ", "to main: .handovers/page.md", "from main: .handovers/from-main.md", "main-only, not carried (modified): ledger.md", "exited with status 3", "report: "} {
		if !strings.Contains(diagnostic, want) {
			t.Fatalf("report lacks %q:\n%s", want, diagnostic)
		}
	}
	if strings.Contains(diagnostic, "git local: ") {
		t.Fatalf("the command's status is reported as a git local error:\n%s", diagnostic)
	}
	if got := readFixture(t, repo.Root, "ledger.md"); got != "row\n" {
		t.Fatalf("a main-only write was carried: %q", got)
	}
	if out := successful(t, repo.Root, "log", "--provenance", "--writer", "carrier-test"); !strings.Contains(out, ".handovers/page.md") {
		t.Fatalf("main has no snapshot by the carrier:\n%s", out)
	}
}

// GL-155: the last sync runs after the command exits, so a write the command
// made just before it exited still reaches main.
func TestRunFinalSyncAfterTheCommandExits(t *testing.T) {
	t.Parallel()
	repo, linked := carrierFixture(t)
	args := append([]string{"run", "--interval", "1h"}, agentCommand("append:.handovers/page.md=last words")...)
	if code, _, diagnostic := callCLI(t, linked, args...); code != 0 {
		t.Fatalf("exit %d: %s", code, diagnostic)
	}
	if got := readFixture(t, repo.Root, ".handovers/page.md"); got != "one\nlast words\n" {
		t.Fatalf("main: %q", got)
	}
}

// GL-155: a signal that would end git local goes to the command; git local
// waits for it, syncs and exits with its status.
func TestRunForwardsSignals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no signals to forward; the console sends Ctrl-C to the command itself")
	}
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			repo, linked := carrierFixture(t)
			ready := filepath.Join(testutil.TempDir(t), "ready")
			args := append([]string{"run", "--interval", "1h"}, agentCommand("trap:"+ready, "append:.handovers/page.md=after the signal", "exit:5")...)
			cmd, _, diagnostic := startCLI(t, linked, args...)
			waitForFile(t, ready)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err := cmd.Wait()
			if code := cmd.ProcessState.ExitCode(); code != 5 {
				t.Fatalf("exit %d (%v), want the command's 5: %s", code, err, diagnostic)
			}
			if got, err := os.ReadFile(ready + ".sig"); err != nil || len(got) == 0 {
				t.Fatalf("the command didn't get the signal: %q %v", got, err)
			}
			if got := readFixture(t, repo.Root, ".handovers/page.md"); got != "one\nafter the signal\n" {
				t.Fatalf("no last sync after the signal: %q", got)
			}
		})
	}
}

// GL-155: a command a signal killed gives 128 plus the signal number.
func TestRunPassesASignalExitStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exit statuses from signals are POSIX")
	}
	t.Parallel()
	_, linked := carrierFixture(t)
	if code, _, diagnostic := callCLI(t, linked, append([]string{"run"}, agentCommand("kill")...)...); code != 128+int(syscall.SIGKILL) {
		t.Fatalf("exit %d, want %d: %s", code, 128+int(syscall.SIGKILL), diagnostic)
	}
}

// GL-155: one carrier per workspace; a second is refused while the first
// runs, and it is free again once the first ends.
func TestRunRefusesASecondCarrier(t *testing.T) {
	t.Parallel()
	_, linked := carrierFixture(t)
	dir := testutil.TempDir(t)
	ready, stop := filepath.Join(dir, "ready"), filepath.Join(dir, "stop")
	first, _, firstDiagnostic := startCLI(t, linked, append([]string{"run", "--interval", "1h"}, agentCommand("touch:"+ready, "waitfor:"+stop+"=")...)...)
	waitForFile(t, ready)
	for _, args := range [][]string{append([]string{"run"}, agentCommand("exit:0")...), {"run", "--attach"}} {
		code, _, diagnostic := callCLI(t, linked, args...)
		if code != 3 || !strings.Contains(diagnostic, "another carrier") {
			t.Fatalf("%v: exit %d: %s", args, code, diagnostic)
		}
	}
	writeFixture(t, dir, "stop", "")
	if err := first.Wait(); err != nil {
		t.Fatalf("first carrier: %v: %s", err, firstDiagnostic)
	}
	if code, _, diagnostic := callCLI(t, linked, append([]string{"run"}, agentCommand("exit:0")...)...); code != 0 {
		t.Fatalf("the lock wasn't released: exit %d: %s", code, diagnostic)
	}
}

// GL-155: the report's JSON shape, in the envelope and in the saved file.
func TestRunReportJSON(t *testing.T) {
	t.Parallel()
	_, linked := carrierFixture(t)
	args := append([]string{"--json", "run", "--writer", "json-test"}, agentCommand("append:.handovers/page.md=json", "append:argument.txt=--api-key=sk-secret", "exit:0")...)
	code, out, diagnostic := callCLI(t, linked, args...)
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, diagnostic)
	}
	report := runReports(t, out)[0]
	for key, want := range map[string]any{"schemaVersion": 1.0, "mode": "run", "mainCheckout": false, "writer": "json-test", "exitCode": 0.0, "syncs": 2.0} {
		if report[key] != want {
			t.Fatalf("%s = %#v, want %#v: %v", key, report[key], want, report)
		}
	}
	for _, key := range []string{"outbound", "inbound", "merged", "skipped", "conflicts", "mainOnlyWrites", "snapshots", "warnings", "errors", "command"} {
		if _, ok := report[key].([]any); !ok {
			t.Fatalf("%s is not a list: %v", key, report)
		}
	}
	if got := report["outbound"].([]any); len(got) != 1 || got[0] != ".handovers/page.md" {
		t.Fatalf("outbound %v", got)
	}
	// GL-186: arguments may hold secrets; the report names the program only.
	if got := report["command"].([]any); len(got) != 1 || report["arguments"] != 4.0 || strings.Contains(out, "sk-secret") {
		t.Fatalf("command %v, arguments %v: %s", got, report["arguments"], out)
	}
	for _, key := range []string{"workspaceId", "root", "mainRoot", "startedAt", "endedAt", "interval", "reportPath"} {
		if s, _ := report[key].(string); s == "" {
			t.Fatalf("%s is empty: %v", key, report)
		}
	}
	path := report["reportPath"].(string)
	if !strings.Contains(filepath.ToSlash(path), "/gitlocal/workspaces/"+report["workspaceId"].(string)+"/runs/") {
		t.Fatalf("report saved at %s", path)
	}
	var saved map[string]any
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &saved) != nil || saved["writer"] != "json-test" || saved["exitCode"] != 0.0 || strings.Contains(string(data), "sk-secret") {
		t.Fatalf("saved report: %v %s", err, data)
	}
}

// GL-155: in the main checkout run only snapshots; there is nothing to carry.
func TestRunInTheMainCheckoutOnlySnapshots(t *testing.T) {
	t.Parallel()
	repo, _ := carrierFixture(t)
	args := append([]string{"--json", "run", "--writer", "main-run"}, agentCommand("append:ledger.md=main row")...)
	code, out, diagnostic := callCLI(t, repo.Root, args...)
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, diagnostic)
	}
	report := runReports(t, out)[0]
	if report["mainCheckout"] != true || report["syncs"] != 0.0 || len(report["snapshots"].([]any)) != 1 {
		t.Fatalf("%v", report)
	}
	if log := successful(t, repo.Root, "log", "--provenance", "--writer", "main-run"); !strings.Contains(log, "ledger.md") {
		t.Fatalf("no snapshot by the carrier:\n%s", log)
	}
}

// GL-155: refusals before the command starts, and a command that can't
// start.
func TestRunRefusals(t *testing.T) {
	t.Parallel()
	repo, _ := carrierFixture(t)
	bare := filepath.Join(testutil.TempDir(t), "wt-bare")
	repo.Git("worktree", "add", "-qb", "wt-bare", bare)
	marker := filepath.Join(testutil.TempDir(t), "started")
	if code, _, diagnostic := callCLI(t, bare, append([]string{"run"}, agentCommand("touch:"+marker)...)...); code == 0 || !strings.Contains(diagnostic, "git local init") {
		t.Fatalf("uninitialized worktree: exit %d: %s", code, diagnostic)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command started in an uninitialized worktree")
	}
	if code, _, diagnostic := callCLI(t, repo.Root, "run", "--", "git-local-no-such-command"); code != 1 || !strings.Contains(diagnostic, "start git-local-no-such-command") {
		t.Fatalf("missing command: exit %d: %s", code, diagnostic)
	}
	for _, args := range [][]string{{"run"}, {"run", "--interval", "0s", "--", "true"}} {
		if code, _, diagnostic := callCLI(t, repo.Root, args...); code != 2 {
			t.Fatalf("%v: exit %d: %s", args, code, diagnostic)
		}
	}
}
