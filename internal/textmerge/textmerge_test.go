package textmerge

import (
	"bytes"
	"context"
	"testing"

	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/testutil"
)

func TestPureInserts(t *testing.T) {
	for _, c := range []struct {
		base, side string
		want       bool
	}{
		{"", "a\n", true},
		{"a\nb\n", "a\nx\nb\n", true},
		{"a\nb\n", "x\na\nb\ny\n", true},
		{"a\nb\n", "a\n", false},
		{"a\nb\n", "a\nB\n", false},
		{"a\nb", "a\nb\n", false},
		{"a\n", "a\n", true},
	} {
		if got := PureInserts([]byte(c.base), []byte(c.side)); got != c.want {
			t.Errorf("PureInserts(%q, %q) = %v", c.base, c.side, got)
		}
	}
}

func TestMerge3(t *testing.T) {
	repo := testutil.New(t)
	r, err := gitexec.New(repo.RunnerEnv())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := context.Background()
	base := "one\ntwo\nthree\n"
	// Edits in different places merge cleanly.
	merged, clean, err := Merge3(ctx, r, []byte("ONE\ntwo\nthree\n"), []byte(base), []byte("one\ntwo\nTHREE\n"))
	if err != nil || !clean || string(merged) != "ONE\ntwo\nTHREE\n" {
		t.Fatalf("%q %v %v", merged, clean, err)
	}
	// Both sides appended: the union keeps both insertions.
	merged, clean, err = Merge3(ctx, r, []byte(base+"wt\n"), []byte(base), []byte(base+"main\n"))
	if err != nil || !clean || string(merged) != base+"wt\nmain\n" {
		t.Fatalf("%q %v %v", merged, clean, err)
	}
	// Both sides changed the same line: a conflict.
	merged, clean, err = Merge3(ctx, r, []byte("one\nTWO-wt\nthree\n"), []byte(base), []byte("one\nTWO-main\nthree\n"))
	if err != nil || clean || len(merged) == 0 {
		t.Fatalf("%q %v %v", merged, clean, err)
	}
	// A side that removed a line is not a pure insert, so no union.
	_, clean, err = Merge3(ctx, r, []byte("one\nthree\nwt\n"), []byte(base), []byte(base+"main\n"))
	if err != nil || clean {
		t.Fatal("removal merged by union", clean, err)
	}
	// Two unrelated files with no common base are not "both appended".
	_, clean, err = Merge3(ctx, r, []byte("worktree file\n"), nil, []byte("main file\n"))
	if err != nil || clean {
		t.Fatal("empty base merged by union", clean, err)
	}
	// A union over the merge limit is a clash, not an error.
	n := gitexec.MergeLimit * 3 / 10
	_, clean, err = Merge3(ctx, r, append([]byte(base), bytes.Repeat([]byte("w\n"), n)...), []byte(base), append([]byte(base), bytes.Repeat([]byte("m\n"), n)...))
	if err != nil || clean {
		t.Fatal("oversized union", clean, err)
	}
}
