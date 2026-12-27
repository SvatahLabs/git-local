package selection

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/testutil"
)

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func writeText(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

var configDir = State{SchemaVersion: 2, Include: []Rule{{"cfg", "directory"}}}

func TestOwnLinkedWorktreesAreSkipped(t *testing.T) {
	r, e := fixture(t)
	r.Commit()
	ctx := context.Background()
	write(t, r, "cfg/settings.json")
	first, second := "cfg/worktrees/one", "cfg/worktrees/deep/two"
	r.Git("worktree", "add", "-q", "--detach", filepath.Join(r.Root, first))
	r.Git("worktree", "add", "-q", "--detach", "--relative-paths", filepath.Join(r.Root, second))
	write(t, r, first+"/note")
	p, err := e.Validate(ctx, mustCanonical(t, configDir))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths(p), []string{"cfg/settings.json"}) || !slices.Equal(p.Worktrees, []string{second, first}) {
		t.Fatal("wrong plan", paths(p), p.Worktrees)
	}
	for _, dir := range p.Directories {
		if strings.HasPrefix(dir, first) || strings.HasPrefix(dir, second) {
			t.Fatal("skipped worktree listed as a directory", dir)
		}
	}
	// Tracking the folder works too, but never the worktree or what's in it.
	if p, err = e.PlanTrack(ctx, Empty(), r.Root, "cfg"); err != nil || len(p.Worktrees) != 2 {
		t.Fatal(p.Worktrees, err)
	}
	for _, arg := range []string{first, first + "/note"} {
		var nested *NestedError
		if _, err = e.PlanTrack(ctx, Empty(), r.Root, arg); !errors.As(err, &nested) || !nested.Own || nested.Path != first {
			t.Fatal("selected", arg, err)
		}
	}
	// Nor does a selected directory that became a worktree quietly save nothing.
	if _, err = e.Validate(ctx, mustCanonical(t, State{SchemaVersion: 2, Include: []Rule{{first, "directory"}}})); err == nil {
		t.Fatal("selected worktree accepted")
	}
	// Restore writes nothing into one.
	if err = e.CheckRestorePath(first + "/note"); err == nil {
		t.Fatal("restore into a worktree allowed")
	}
	// The same from a linked worktree that holds another one.
	outer := filepath.Join(testutil.TempDir(t), "outer")
	r.Git("worktree", "add", "-q", "--detach", outer)
	r.Git("worktree", "add", "-q", "--detach", filepath.Join(outer, "cfg/worktrees/inner"))
	linked, err := New(e.git, outer, filepath.Join(r.Root, ".git/worktrees/outer"))
	if err != nil {
		t.Fatal(err)
	}
	defer linked.Close()
	if p, err = linked.Validate(ctx, mustCanonical(t, configDir)); err != nil || !slices.Equal(p.Worktrees, []string{"cfg/worktrees/inner"}) {
		t.Fatal(p.Worktrees, err)
	}
}

// Anything that isn't a registered worktree of this repository, on both
// sides, is refused as before.
func TestOtherRepositoriesAreStillRefused(t *testing.T) {
	r, e := fixture(t)
	r.Commit()
	ctx := context.Background()
	at := func(p string) string { return filepath.Join(r.Root, filepath.FromSlash(p)) }
	if err := os.MkdirAll(at("cfg"), 0700); err != nil {
		t.Fatal(err)
	}
	other := testutil.New(t)
	other.Commit()
	admin := func(name string) string { return at(".git/worktrees/" + name) }
	cases := map[string]func(){
		"clone":            func() { r.Git("clone", "-q", r.Root, at("cfg/x")) },
		"foreign worktree": func() { other.Git("worktree", "add", "-q", "--detach", at("cfg/x")) },
		"bare repository":  func() { r.Git("init", "-q", "--bare", at("cfg/x")) },
		"moved": func() {
			r.Git("worktree", "add", "-q", "--detach", at("cfg/moved"))
			rename(t, at("cfg/moved"), at("cfg/x"))
		},
		"pruned": func() {
			r.Git("worktree", "add", "-q", "--detach", at("cfg/x"))
			if err := os.RemoveAll(admin("x")); err != nil {
				t.Fatal(err)
			}
		},
		"copy": func() {
			r.Git("worktree", "add", "-q", "--detach", at("real"))
			pointer, err := os.ReadFile(at("real/.git"))
			if err != nil {
				t.Fatal(err)
			}
			writeText(t, at("cfg/x/.git"), string(pointer))
		},
		"pointer to the repository": func() { writeText(t, at("cfg/x/.git"), "gitdir: "+at(".git")+"\n") },
		"pointer below worktrees": func() {
			writeText(t, at(".git/worktrees/a/b/gitdir"), at("cfg/x/.git")+"\n")
			writeText(t, at("cfg/x/.git"), "gitdir: "+at(".git/worktrees/a/b")+"\n")
		},
		"submodule": func() {
			writeText(t, at(".git/modules/x/gitdir"), at("cfg/x/.git")+"\n")
			writeText(t, at("cfg/x/.git"), "gitdir: "+at(".git/modules/x")+"\n")
		},
		"garbage pointer": func() { writeText(t, at("cfg/x/.git"), "gitdir: \x00\n") },
		"empty pointer":   func() { writeText(t, at("cfg/x/.git"), "") },
		"huge pointer":    func() { writeText(t, at("cfg/x/.git"), "gitdir: "+strings.Repeat("a", pointerLimit)) },
	}
	if runtime.GOOS != "windows" {
		cases["linked registration"] = func() {
			other.Git("worktree", "add", "-q", "--detach", at("cfg/x"))
			if err := os.MkdirAll(at(".git/worktrees"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(other.Root, ".git/worktrees/x"), admin("y")); err != nil {
				t.Fatal(err)
			}
			writeText(t, at("cfg/x/.git"), "gitdir: "+admin("y")+"\n")
		}
		cases["linked pointer"] = func() {
			r.Git("worktree", "add", "-q", "--detach", at("cfg/x"))
			rename(t, at("cfg/x/.git"), at("pointer"))
			if err := os.Symlink(at("pointer"), at("cfg/x/.git")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				for _, p := range []string{at("cfg/x"), at("real"), at("pointer"), at(".git/worktrees"), at(".git/modules"), filepath.Join(other.Root, ".git/worktrees")} {
					if err := os.RemoveAll(p); err != nil {
						t.Fatal(err)
					}
				}
			}()
			make()
			var nested *NestedError
			if p, err := e.Validate(ctx, mustCanonical(t, configDir)); !errors.As(err, &nested) || nested.Own || nested.Path != "cfg/x" {
				t.Fatal("not refused", p.Worktrees, err)
			}
			if nested.Bare != (name == "bare repository") {
				t.Fatal("wrong kind", nested)
			}
		})
	}
}

func TestNestedCommandIsQuotedForTheShell(t *testing.T) {
	for _, c := range []struct{ root, path, want string }{
		{"/r", "cfg/x", "git -C /r local untrack cfg/x"},
		{"/r", ".claude/worktrees/one", "git -C /r local untrack .claude/worktrees"},
		{"/r", "a/.worktrees/one", "git -C /r local untrack a/.worktrees"},
		{"/my repo", "it's", `git -C '/my repo' local untrack 'it'\''s'`},
		{"/r", "-x", "git -C /r local untrack -- -x"},
		{"/r", "a\x1b[31m'\\", `git -C /r local untrack $'a\033[31m\'\\'`},
		{"/r", "a\u202eb", `git -C /r local untrack $'a\342\200\256b'`},
	} {
		e := &NestedError{Root: c.root, Path: c.path}
		if got := e.Command(); got != c.want {
			t.Errorf("%q: got %s, want %s", c.path, got, c.want)
		}
	}
	bash, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		return
	}
	for _, s := range []string{"plain", "it's", "a b", "$(x)`y`\"", "a\x1b'\\\t1", "caf\u00e9", "a\u202e7"} {
		out, err := exec.Command(bash, "-c", "printf %s "+shellWord(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("%q: the shell read %q from %s: %v", s, out, shellWord(s), err)
		}
	}
}

func TestSkippedWarningIsBounded(t *testing.T) {
	if got := SkippedWarning("/r", nil); got != "" {
		t.Fatal(got)
	}
	got := SkippedWarning("/r", []string{"a", "b", "c", "d", "e", "f", "g\x1b"})
	if !strings.Contains(got, `"e" and 2 more in`) || strings.Contains(got, "\x1b") {
		t.Fatal(got)
	}
}
