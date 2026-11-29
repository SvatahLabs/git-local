package contextfile

import (
	"fmt"
	"strings"
	"testing"
)

func paths(items []Item) []string {
	out := []string{}
	for _, i := range items {
		out = append(out, i.Path)
	}
	return out
}

func handover(path, branch, status, kind, updated string) Item {
	return Item{Path: path, Branch: branch, Status: status, Kind: kind, Updated: updated, Title: "T " + path, Archived: Archived(path)}
}

func TestBuildFiltersByBranchAndOrdersActiveFirst(t *testing.T) {
	handovers := []Item{
		handover(".handovers/a.md", "wave-13", "done", KindAuthored, "2026-11-29"),
		handover(".handovers/b.md", "wave-13", "active", KindAuthored, "2026-11-01"),
		handover(".handovers/c-compact.md", "wave-13", "", KindMechanical, "2026-11-28"),
		handover(".handovers/d-compact.md", "wave-12", "", KindMechanical, "2026-11-29"),
		handover(".handovers/e.md", "wave-12", "active", KindAuthored, "2026-11-10"),
		handover(".handovers/f.md", "", "", KindAuthored, "2026-11-20"),
		handover(".handovers/archive/g.md", "wave-13", "active", KindAuthored, "2026-11-29"),
	}
	wt := handover(".handovers/h.md", "", "", KindAuthored, "2026-11-05")
	wt.Worktree = "GitLocal-wt/w13"
	handovers = append(handovers, wt)
	pages := []Item{{Path: "continuous-learning/shell-traps.md", Area: "shell", Updated: "2026-11-02"}, {Path: "continuous-learning/README.md", Area: "index", Updated: "2026-10-01"}}
	b := Build(handovers, pages, Options{Branch: "wave-13", Worktree: "GitLocal-wt/w13"})
	if got, want := strings.Join(paths(b.CurrentBranch), " "), ".handovers/b.md .handovers/a.md .handovers/c-compact.md .handovers/h.md"; got != want {
		t.Fatalf("current branch: %s", got)
	}
	if got, want := strings.Join(paths(b.Recent), " "), ".handovers/e.md .handovers/f.md"; got != want {
		t.Fatalf("recent: %s", got)
	}
	if got, want := strings.Join(paths(b.Learning), " "), "continuous-learning/README.md continuous-learning/shell-traps.md"; got != want {
		t.Fatalf("learning: %s", got)
	}
	if b.LeftOut != (LeftOut{Mechanical: 1, Archived: 1}) {
		t.Fatalf("%+v", b.LeftOut)
	}
	lines := strings.Split(strings.TrimSuffix(b.Text, "\n"), "\n")
	if lines[0] != TrustRule {
		t.Fatalf("first line %q", lines[0])
	}
	for _, want := range []string{
		"Handovers for branch wave-13 or worktree GitLocal-wt/w13 (active first, then newest):",
		"- 2026-11-01 .handovers/b.md [active] by unknown: T .handovers/b.md",
		"- 2026-11-28 .handovers/c-compact.md [mechanical] by unknown: T .handovers/c-compact.md",
		"- 2026-11-02 continuous-learning/shell-traps.md [shell] by unknown",
		"Left out: 1 mechanical handovers of other branches, 1 files in archive/ folders. List the folders to see them.",
	} {
		if !strings.Contains(b.Text, want+"\n") {
			t.Fatalf("no %q in\n%s", want, b.Text)
		}
	}
	all := Build(handovers, pages, Options{Branch: "wave-13", All: true})
	if len(all.CurrentBranch) != 4 || len(all.Recent) != 4 || all.LeftOut != (LeftOut{}) || strings.Contains(all.Text, "Left out") {
		t.Fatalf("--all: %v %v %+v", paths(all.CurrentBranch), paths(all.Recent), all.LeftOut)
	}
	none := Build(nil, nil, Options{})
	if none.Text != TrustRule+"\nNo handovers or learning pages in this checkout.\n" {
		t.Fatalf("%q", none.Text)
	}
}

func TestBuildKeepsTheNewestAndTheCap(t *testing.T) {
	var handovers []Item
	for i := 0; i < 400; i++ {
		branch := "other"
		if i%20 == 0 {
			branch = "mine"
		}
		h := handover(fmt.Sprintf(".handovers/2026-11-%02d-%03d.md", i%28+1, i), branch, "", KindAuthored, fmt.Sprintf("2026-11-%02d", i%28+1))
		h.Title = strings.Repeat("long title ", 20)
		h.Writer = "git-local-run"
		handovers = append(handovers, h)
	}
	var pages []Item
	for i := 0; i < 90; i++ {
		pages = append(pages, Item{Path: fmt.Sprintf("continuous-learning/area%02d-topic.md", i), Area: fmt.Sprintf("area%02d", i), Updated: "2026-11-01", Title: "A page"})
	}
	b := Build(handovers, pages, Options{Branch: "mine"})
	if len(b.CurrentBranch) != BranchCount || b.CurrentBranch[0].Updated < b.CurrentBranch[9].Updated {
		t.Fatalf("current: %v", paths(b.CurrentBranch))
	}
	if len(b.Text) > CapBytes || strings.Count(b.Text, "\n") > CapLines {
		t.Fatalf("over the cap: %d bytes, %d lines", len(b.Text), strings.Count(b.Text, "\n"))
	}
	shown := len(b.CurrentBranch) + len(b.Recent) + len(b.Learning)
	if b.LeftOut.Older != 400-BranchCount-RecentCount || b.LeftOut.OverCap != BranchCount+RecentCount+90-shown || b.LeftOut.OverCap == 0 {
		t.Fatalf("%+v, %d shown", b.LeftOut, shown)
	}
	if !strings.Contains(b.Text, fmt.Sprintf("%d entries over the 8 KiB, 120-line cap", b.LeftOut.OverCap)) {
		t.Fatalf("no cap line:\n%s", b.Text[len(b.Text)-300:])
	}
	if strings.Contains(b.Text, strings.Repeat("long title ", 8)) || !strings.Contains(b.Text, "by git-local-run: long title") {
		t.Fatal("titles aren't shortened")
	}
}
