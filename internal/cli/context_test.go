package cli

import (
	"encoding/json"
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
