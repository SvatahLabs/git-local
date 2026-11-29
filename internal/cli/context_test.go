package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/contextfile"
	"github.com/SvatahLabs/git-local/internal/testutil"
)

type briefingJSON struct {
	Data struct {
		TrustRule     string             `json:"trustRule"`
		Root          string             `json:"root"`
		Branch        string             `json:"branch"`
		CurrentBranch []contextfile.Item `json:"currentBranch"`
		Recent        []contextfile.Item `json:"recent"`
		Learning      []contextfile.Item `json:"learning"`
		LeftOut       map[string]int     `json:"leftOut"`
	} `json:"data"`
	Warnings []string `json:"warnings"`
}

func briefing(t *testing.T, cwd string, args ...string) briefingJSON {
	t.Helper()
	var b briefingJSON
	out := successful(t, cwd, append([]string{"--json", "context"}, args...)...)
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return b
}

func itemPaths(items []contextfile.Item) string {
	var paths []string
	for _, item := range items {
		paths = append(paths, item.Path)
	}
	return strings.Join(paths, " ")
}

// GL-157: git local context lists the current branch's handovers first, then
// recent authored ones and the learning index, with each file's last writer.
func TestContextBriefing(t *testing.T) {
	t.Parallel()
	_, linked := carrierFixture(t)
	writeFixture(t, linked, ".handovers/2026-11-20-wt-session.md", "---\ntopic: wt-session\nbranch: wt-run\nstatus: active\n---\n# WT session\n")
	writeFixture(t, linked, ".handovers/2026-11-26-later.md", "# Later notes\n")
	writeFixture(t, linked, ".handovers/2026-11-25-1200-other-compact.md", "# Handover: other (automatic)\n| Branch / HEAD | `other` / abc |\n")
	writeFixture(t, linked, ".handovers/archive/2026-11-27-old.md", "# Old\n")
	writeFixture(t, linked, "continuous-learning/shell-traps.md", "# Shell traps\n### Entry\nupdated: 2026-11-02\n")
	writeFixture(t, linked, "continuous-learning/README.md", "# Learning\n")
	successful(t, linked, "track", "continuous-learning")
	successful(t, linked, "commit", "-m", "notes", "--writer", "ctx-test")

	b := briefing(t, linked)
	if b.Data.TrustRule != contextfile.TrustRule || b.Data.Branch != "wt-run" || b.Data.Root != linked && !strings.HasSuffix(b.Data.Root, "/wt-run") {
		t.Fatalf("%+v", b.Data)
	}
	if got := itemPaths(b.Data.CurrentBranch); got != ".handovers/2026-11-20-wt-session.md" {
		t.Fatalf("current branch: %s", got)
	}
	// page.md has no date in its name, so its date is its modification time.
	if got := itemPaths(b.Data.Recent); got != ".handovers/page.md .handovers/2026-11-26-later.md" && got != ".handovers/2026-11-26-later.md .handovers/page.md" {
		t.Fatalf("recent: %s", got)
	}
	if got := itemPaths(b.Data.Learning); got != "continuous-learning/README.md continuous-learning/shell-traps.md" {
		t.Fatalf("learning: %s", got)
	}
	if b.Data.LeftOut["mechanical"] != 1 || b.Data.LeftOut["archived"] != 1 || b.Data.LeftOut["older"] != 0 || b.Data.LeftOut["overCap"] != 0 {
		t.Fatalf("left out: %v", b.Data.LeftOut)
	}
	session := b.Data.CurrentBranch[0]
	if session.Writer != "ctx-test" || session.Status != "active" || session.Title != "WT session" || !session.FrontMatter {
		t.Fatalf("%+v", session)
	}
	if page := b.Data.Learning[1]; page.Area != "shell" || page.Updated != "2026-11-02" || page.Writer != "ctx-test" {
		t.Fatalf("%+v", page)
	}

	text := successful(t, linked, "context")
	lines := strings.Split(text, "\n")
	if lines[0] != contextfile.TrustRule || len(text) > contextfile.CapBytes {
		t.Fatalf("%s", text)
	}
	for _, want := range []string{
		"- 2026-11-20 .handovers/2026-11-20-wt-session.md [active] by ctx-test: WT session\n",
		"- 2026-11-02 continuous-learning/shell-traps.md [shell] by ctx-test: Shell traps\n",
		"Left out: 1 mechanical handovers of other branches, 1 files in archive/ folders. List the folders to see them.\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "Handover: other") || strings.Contains(text, "# ") {
		t.Fatalf("the briefing holds file bodies or left-out files:\n%s", text)
	}

	other := briefing(t, linked, "--branch", "other")
	if got := itemPaths(other.Data.CurrentBranch); got != ".handovers/2026-11-25-1200-other-compact.md" {
		t.Fatalf("--branch other: %s", got)
	}
	if all := briefing(t, linked, "--all"); len(all.Data.Recent) != 4 || all.Data.LeftOut["mechanical"]+all.Data.LeftOut["archived"] != 0 {
		t.Fatalf("--all: %s %v", itemPaths(all.Data.Recent), all.Data.LeftOut)
	}
}

// GL-157: without git-local the briefing still lists the files, with unknown
// writers and a warning.
func TestContextWithoutGitLocal(t *testing.T) {
	t.Parallel()
	repo := testutil.New(t)
	repo.Commit()
	isolateHome(t, testutil.TempDir(t))
	writeFixture(t, repo.Root, ".handovers/notes.md", "# Notes\n")
	b := briefing(t, repo.Root)
	if itemPaths(b.Data.Recent) != ".handovers/notes.md" || b.Data.Recent[0].Writer != "" || len(b.Warnings) != 1 || !strings.Contains(b.Warnings[0], "writers are unknown") {
		t.Fatalf("%+v %v", b.Data, b.Warnings)
	}
	code, out, diagnostic := callCLI(t, repo.Root, "context")
	if code != 0 || !strings.Contains(out, ".handovers/notes.md [") && !strings.Contains(out, ".handovers/notes.md by unknown: Notes") || !strings.Contains(diagnostic, "warning: writers are unknown") {
		t.Fatalf("exit %d: %s%s", code, out, diagnostic)
	}
	if code, _, diagnostic := callCLI(t, repo.Root, "context", "extra"); code != 2 {
		t.Fatalf("exit %d: %s", code, diagnostic)
	}
}

// GL-157: in the main checkout the worktree key doesn't scope the briefing:
// a handover written there on another branch isn't listed as this branch's.
func TestContextMainCheckoutMatchesTheBranchOnly(t *testing.T) {
	t.Parallel()
	repo, _ := carrierFixture(t)
	name := filepath.Base(repo.Root)
	writeFixture(t, repo.Root, ".handovers/2026-11-20-other-compact.md", "---\nbranch: other\nworktree: "+name+"\nkind: mechanical\n---\n# Other branch\n")
	writeFixture(t, repo.Root, ".handovers/2026-11-21-other.md", "---\nbranch: other\nworktree: "+name+"\n---\n# Other authored\n")
	b := briefing(t, repo.Root)
	if got := itemPaths(b.Data.CurrentBranch); strings.Contains(got, "other") {
		t.Fatalf("the main checkout's worktree key pulled in another branch: %s", got)
	}
	if !strings.Contains(itemPaths(b.Data.Recent), "2026-11-21-other.md") || b.Data.LeftOut["mechanical"] != 1 {
		t.Fatalf("recent %s, left out %v", itemPaths(b.Data.Recent), b.Data.LeftOut)
	}
}

// GL-157: a learning page longer than a head shows its newest updated: date.
func TestContextLongLearningPageDate(t *testing.T) {
	t.Parallel()
	_, linked := carrierFixture(t)
	page := "# Long page\n\n### First\nupdated: 2026-01-05\n" + strings.Repeat("filler line with some words to make the page longer than a head\n", 200) + "\n### Newest\nupdated: 2026-11-20\n"
	writeFixture(t, linked, "continuous-learning/long.md", page)
	b := briefing(t, linked)
	if len(b.Data.Learning) != 1 || b.Data.Learning[0].Updated != "2026-11-20" {
		t.Fatalf("%+v", b.Data.Learning)
	}
}

// GL-157: a file the briefing can't read is left out with a note; the rest
// is listed.
func TestContextSkipsAnUnreadableFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions and a non-root user")
	}
	t.Parallel()
	_, linked := carrierFixture(t)
	writeFixture(t, linked, ".handovers/2026-11-20-secret.md", "# Secret\n")
	writeFixture(t, linked, ".handovers/sub/2026-11-21-x.md", "# X\n")
	if err := os.Chmod(filepath.Join(linked, ".handovers", "2026-11-20-secret.md"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(linked, ".handovers", "sub"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(linked, ".handovers", "sub"), 0o755) })
	b := briefing(t, linked)
	if !strings.Contains(itemPaths(append(b.Data.CurrentBranch, b.Data.Recent...)), ".handovers/page.md") || b.Data.LeftOut["unreadable"] != 2 {
		t.Fatalf("listed %s, left out %v", itemPaths(append(b.Data.CurrentBranch, b.Data.Recent...)), b.Data.LeftOut)
	}
	if out := successful(t, linked, "context"); !strings.Contains(out, "2 unreadable files") {
		t.Fatalf("no note:\n%s", out)
	}
}
