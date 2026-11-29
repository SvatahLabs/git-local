package contextfile

import (
	"reflect"
	"testing"
	"time"
)

func TestParseFrontMatter(t *testing.T) {
	data := []byte("---\ntopic: wave-13\nbranch: \"feat: x\"\nnote: 'it''s kept'\nextra-key: kept\n---\n# Title\nbody\n")
	f, ok := Parse(data)
	if !ok {
		t.Fatal("no front matter")
	}
	want := []Field{{"topic", "wave-13"}, {"branch", "feat: x"}, {"note", "it's kept"}, {"extra-key", "kept"}}
	if !reflect.DeepEqual(f.Fields, want) {
		t.Fatalf("%#v", f.Fields)
	}
	if got := string(data[f.End:]); got != "# Title\nbody\n" {
		t.Fatalf("body %q", got)
	}
	if f.Get("missing") != "" || f.Get("extra-key") != "kept" {
		t.Fatal("Get")
	}
	crlf := []byte("---\r\nkind: mechanical\r\n---\r\nbody")
	if f, ok := Parse(crlf); !ok || f.Get("kind") != "mechanical" || string(crlf[f.End:]) != "body" {
		t.Fatalf("CRLF: %v %#v", ok, f)
	}
	for _, bad := range []string{"# no front matter\n", "---\ntopic: x\n", "---\nnot a key line\n---\n", "--- \ntopic: x\n---\n", ""} {
		if _, ok := Parse([]byte(bad)); ok {
			t.Fatalf("%q parsed", bad)
		}
	}
}

func TestReadHandoverFallsBackWithoutFrontMatter(t *testing.T) {
	modified := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	compact := "# Handover: wave-12 (automatic)\n\n| | |\n|---|---|\n| Branch / HEAD | `wave-12` / abc fix |\n"
	got := ReadHandover("2026-11-28-1418-wave-12-1a2b-compact.md", []byte(compact), modified)
	want := Handover{Topic: "wave-12-1a2b", Title: "Handover: wave-12 (automatic)", Branch: "wave-12", Kind: KindMechanical, Updated: "2026-11-28"}
	if got != want {
		t.Fatalf("%+v", got)
	}
	got = ReadHandover("notes.md", []byte("intro\n## Decided\n"), modified)
	want = Handover{Topic: "notes", Title: "Decided", Kind: KindAuthored, Updated: "2026-11-03"}
	if got != want {
		t.Fatalf("%+v", got)
	}
}

func TestReadHandoverPrefersFrontMatter(t *testing.T) {
	head := "---\ntopic: carrier\nbranch: wave-13\nworktree: GitLocal\nstatus: active\nkind: mechanical\nupdated: 2026-11-29\n---\n# Wave 13\n| Branch / HEAD | `other` |\n"
	got := ReadHandover("2026-11-01-old-name-compact.md", []byte(head), time.Time{})
	want := Handover{Topic: "carrier", Title: "Wave 13", Branch: "wave-13", Worktree: "GitLocal", Status: "active", Kind: KindMechanical, Updated: "2026-11-29", FrontMatter: true}
	if got != want {
		t.Fatalf("%+v", got)
	}
	// An unknown kind falls back to the file name's.
	if got := ReadHandover("2026-11-01-x.md", []byte("---\nkind: draft\n---\n"), time.Time{}); got.Kind != KindAuthored {
		t.Fatalf("%+v", got)
	}
}

func TestReadPage(t *testing.T) {
	modified := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	page := "# Shell traps\n\n### Entry one\nupdated: 2026-11-02\n### Entry two\nupdated: 2026-11-20\n"
	if got := ReadPage("shell-and-scripting-traps.md", []byte(page), modified); got != (Page{Area: "shell", Title: "Shell traps", Updated: "2026-11-20"}) {
		t.Fatalf("%+v", got)
	}
	if got := ReadPage("README.md", []byte("# Learning\n"), modified); got != (Page{Area: "index", Title: "Learning", Updated: "2026-10-01"}) {
		t.Fatalf("%+v", got)
	}
	if got := ReadPage("web-x.md", []byte("---\narea: web-reader\nupdated: 2026-11-29\n---\n# Web\n"), modified); got != (Page{Area: "web-reader", Title: "Web", Updated: "2026-11-29", FrontMatter: true}) {
		t.Fatalf("%+v", got)
	}
}
