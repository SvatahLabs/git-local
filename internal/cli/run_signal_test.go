//go:build darwin || linux

package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SvatahLabs/git-local/internal/testutil"
)

// GL-186: under nohup a hangup is ignored by the carrier and by its command.
func TestRunKeepsAnIgnoredHangupIgnored(t *testing.T) {
	if _, err := exec.LookPath("nohup"); err != nil {
		t.Skip("no nohup")
	}
	t.Parallel()
	_, linked := carrierFixture(t)
	ready := filepath.Join(testutil.TempDir(t), "ready")
	args := append([]string{"run", "--interval", "1h"}, agentCommand("touch:"+ready, "sleep:2s", "exit:7")...)
	cmd := exec.Command("nohup", testBinary, "-test.run=^TestCLIChild$", "-test.timeout=10m")
	cmd.Dir, cmd.Env = linked, childEnv(t, args)
	var diagnostic strings.Builder
	cmd.Stderr = &diagnostic
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, ready)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 7 {
		t.Fatalf("exit %d, want the command's 7 (the hangup reached it): %s", code, diagnostic.String())
	}
}

// GL-186: a Ctrl-C typed in the terminal reaches the command once, also when
// the carrier's standard input isn't the terminal.
func TestRunTerminalInterruptReachesTheCommandOnce(t *testing.T) {
	t.Parallel()
	_, linked := carrierFixture(t)
	master, slave := openPTY(t)
	ready := filepath.Join(testutil.TempDir(t), "ready")
	args := append([]string{"run", "--interval", "1h"}, agentCommand("count:"+ready, "exit:5")...)
	cmd := exec.Command(testBinary, "-test.run=^TestCLIChild$", "-test.timeout=10m")
	cmd.Dir, cmd.Env = linked, childEnv(t, args)
	var diagnostic strings.Builder
	cmd.Stderr = &diagnostic
	cmd.ExtraFiles = []*os.File{slave}
	// Its own session with the terminal as its controlling terminal, so the
	// carrier and its command are the terminal's foreground process group;
	// standard input stays /dev/null.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	// Read what the terminal echoes (^C): a session leader's exit waits for
	// its terminal's output to drain.
	go io.Copy(io.Discard, master)
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	})
	waitForFile(t, ready)
	if _, err := master.Write([]byte{3}); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, ready+".count")
	if got, _ := os.ReadFile(ready + ".count"); string(got) != "1" {
		t.Fatalf("the command got %s interrupts for one Ctrl-C", got)
	}
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 5 {
		t.Fatalf("exit %d (%v): %s", cmd.ProcessState.ExitCode(), err, diagnostic.String())
	}
}

// GL-186: signals that arrive once the command has exited don't cut the last
// sync: the carrier finishes it, saves the report and exits with the
// command's status.
func TestRunSignalsDuringTheLastSync(t *testing.T) {
	t.Parallel()
	repo, linked := carrierFixture(t)
	ready := filepath.Join(testutil.TempDir(t), "ready")
	args := append([]string{"run", "--interval", "1h"}, agentCommand("trap:"+ready, "append:.handovers/page.md=after the signal", "exit:5")...)
	cmd, _, diagnostic := startCLI(t, linked, args...)
	waitForFile(t, ready)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	// Keep signalling until the carrier exits: some arrive while the command
	// runs, the rest during the last sync.
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-tick.C:
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
	}
	if code := cmd.ProcessState.ExitCode(); code != 5 || !strings.Contains(diagnostic.String(), "report: ") {
		t.Fatalf("exit %d, want the command's 5 with a saved report: %s", code, diagnostic)
	}
	if got := readFixture(t, repo.Root, ".handovers/page.md"); got != "one\nafter the signal\n" {
		t.Fatalf("no last sync: %q", got)
	}
}
