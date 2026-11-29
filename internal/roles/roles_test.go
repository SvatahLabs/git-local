package roles

import (
	"strings"
	"testing"
)

func TestDecodeIsStrictAndCanonical(t *testing.T) {
	good := "{\n  \"schemaVersion\": 1,\n  \"roles\": [\n    {\n      \"path\": \"a\",\n      \"kind\": \"directory\",\n      \"role\": \"mirrored\"\n    }\n  ]\n}\n"
	s, err := Decode([]byte(good))
	if err != nil || len(s.Roles) != 1 {
		t.Fatal(s, err)
	}
	if out, err := Encode(s); err != nil || string(out) != good {
		t.Fatalf("%q %v", out, err)
	}
	for name, data := range map[string]string{
		"unknown field":  `{"schemaVersion":1,"roles":[],"extra":true}`,
		"missing roles":  `{"schemaVersion":1}`,
		"schema":         `{"schemaVersion":2,"roles":[]}`,
		"trailing":       `{"schemaVersion":1,"roles":[]} {}`,
		"role":           `{"schemaVersion":1,"roles":[{"path":"a","kind":"file","role":"per-worktree"}]}`,
		"kind":           `{"schemaVersion":1,"roles":[{"path":"a","kind":"link","role":"mirrored"}]}`,
		"absolute":       `{"schemaVersion":1,"roles":[{"path":"/a","kind":"file","role":"mirrored"}]}`,
		"traversal":      `{"schemaVersion":1,"roles":[{"path":"../a","kind":"file","role":"mirrored"}]}`,
		"nested":         `{"schemaVersion":1,"roles":[{"path":"a","kind":"directory","role":"mirrored"},{"path":"a/b","kind":"file","role":"main-only"}]}`,
		"duplicate path": `{"schemaVersion":1,"roles":[{"path":"a","kind":"file","role":"mirrored"},{"path":"a","kind":"file","role":"main-only"}]}`,
	} {
		if _, err := Decode([]byte(data)); err == nil {
			t.Error(name, "accepted")
		}
	}
}

func TestLookupWithAndPaths(t *testing.T) {
	s, err := Empty().With("ctx", &Entry{Path: "ctx", Kind: "directory", Role: Mirrored})
	if err != nil {
		t.Fatal(err)
	}
	if s, err = s.With("ledger.md", &Entry{Path: "ledger.md", Kind: "file", Role: MainOnly}); err != nil {
		t.Fatal(err)
	}
	// A sibling sharing a name prefix is not covered.
	for path, want := range map[string]string{"ctx": Mirrored, "ctx/a/b": Mirrored, "ctx2": "", "ledger.md": MainOnly, "ledger.md/x": ""} {
		e, ok := s.Lookup(path)
		if ok != (want != "") || e.Role != want {
			t.Error(path, e, ok)
		}
	}
	if len(s.Paths(Mirrored)) != 1 || len(s.Paths(MainOnly)) != 1 {
		t.Fatal(s)
	}
	if s, err = s.With("ctx", nil); err != nil || len(s.Roles) != 1 {
		t.Fatal(s, err)
	}
	if _, err = s.With("ledger.md/x", &Entry{Path: "ledger.md/x", Kind: "file", Role: Mirrored}); err != nil {
		// a file role covers only its own path
		t.Fatal(err)
	}
	if _, err = s.With("", &Entry{Path: "", Kind: "file", Role: Mirrored}); err == nil || !strings.Contains(err.Error(), "invalid role path") {
		t.Fatal(err)
	}
}
