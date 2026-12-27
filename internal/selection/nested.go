package selection

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/SvatahLabs/git-local/internal/storage"
)

// NestedError reports a folder in or above a selection that holds another
// repository, or Git metadata git-local can't attribute.
type NestedError struct {
	Root, Path string
	Bare       bool
	// Own marks a linked worktree of this repository.
	Own bool
}

func (e *NestedError) Error() string {
	switch {
	case e.Own:
		return fmt.Sprintf("%q is a linked worktree of this repository, which this checkout can't select; run git local inside it, or leave it out here: %s", e.Path, e.Command())
	case e.Bare:
		return fmt.Sprintf("nested bare repository at %q; to leave it out: %s (files and saved history stay)", e.Path, e.Command())
	}
	return fmt.Sprintf("nested repository or Git metadata at %q; to leave it out: %s (files and saved history stay)", e.Path, e.Command())
}

// Command is the shell command that takes the folder out of the selection,
// from any directory. A folder in a "worktrees" folder names that one, so the
// next worktree there needs no command of its own.
func (e *NestedError) Command() string {
	p := e.Path
	if parent := path.Dir(p); strings.TrimPrefix(path.Base(parent), ".") == "worktrees" {
		p = parent
	}
	separator := ""
	if strings.HasPrefix(p, "-") {
		separator = "-- "
	}
	return "git -C " + shellWord(e.Root) + " local untrack " + separator + shellWord(p)
}

// shellWord quotes s for a POSIX shell when it needs quoting. Characters that
// don't print are escaped, so a crafted name can't drive the terminal.
func shellWord(s string) string {
	plain, printable := s != "", true
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("/._-+:@%", c)) {
			plain = false
		}
		if !unicode.IsPrint(c) || c == unicode.ReplacementChar {
			printable = false
		}
	}
	if plain {
		return s
	}
	if printable {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	var b strings.Builder
	b.WriteString("$'")
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, `\%03o`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// HasGitMetadata reports whether a folder with these entries is the top of a
// repository or worktree, or holds Git metadata.
func HasGitMetadata(entries []os.DirEntry) bool {
	git, bare := gitMetadata(entries)
	return git || bare
}

func gitMetadata(entries []os.DirEntry) (git, bare bool) {
	found := map[string]bool{}
	for _, entry := range entries {
		key := storage.AliasKey(entry.Name())
		found[key] = true
		if key == ".git" || strings.HasPrefix(key, "git~") {
			git = true
		}
	}
	return git, found["head"] && found["config"] && found["objects"] && found["refs"]
}

// nested returns a NestedError when the folder dir, which has these entries,
// is another repository, a worktree or a bare repository; otherwise nil.
func (e *Engine) nested(dir string, entries []os.DirEntry) *NestedError {
	git, bare := gitMetadata(entries)
	if !git && !bare {
		return nil
	}
	return &NestedError{Root: e.root, Path: dir, Bare: !git, Own: git && !bare && e.ownWorktree(dir, entries)}
}

// pointerLimit bounds the pointer files Git keeps between a linked worktree
// and its administrative directory.
const pointerLimit = 64 << 10

// ownWorktree reports whether dir is a linked worktree of this repository.
// Both sides must agree: dir/.git names an administrative directory directly
// in this repository's worktrees folder, and that directory's gitdir file
// names dir/.git. A copied, forged, moved or pruned worktree fails this and is
// treated like any other repository.
func (e *Engine) ownWorktree(dir string, entries []os.DirEntry) bool {
	metadata := 0
	for _, entry := range entries {
		if key := storage.AliasKey(entry.Name()); key == ".git" || strings.HasPrefix(key, "git~") {
			metadata++
			if entry.Name() != ".git" || !entry.Type().IsRegular() {
				return false
			}
		}
	}
	if metadata != 1 {
		return false
	}
	name := dir + "/.git"
	data, err := e.files.ReadFile(name, pointerLimit)
	if err != nil {
		return false
	}
	target, ok := strings.CutPrefix(string(data), "gitdir: ")
	if !ok {
		return false
	}
	folder := filepath.Join(e.root, filepath.FromSlash(dir))
	admin, ok := pointer(folder, target)
	if !ok {
		return false
	}
	common, err := e.common()
	if err != nil || !sameDir(filepath.Dir(admin), filepath.Join(common, "worktrees")) {
		return false
	}
	// A symbolic link there could lead to another repository's worktree.
	if info, err := os.Lstat(admin); err != nil || !info.IsDir() {
		return false
	}
	d, err := storage.OpenDir(admin)
	if err != nil {
		return false
	}
	defer d.Close()
	if data, err = d.ReadFile("gitdir", pointerLimit); err != nil {
		return false
	}
	back, ok := pointer(admin, string(data))
	if !ok || filepath.Base(back) != ".git" {
		return false
	}
	return sameDir(filepath.Dir(back), folder)
}

// pointer reads a path Git wrote to a file, relative to base unless absolute.
func pointer(base, text string) (string, bool) {
	text = strings.TrimRight(text, "\r\n")
	if text == "" || strings.ContainsAny(text, "\x00\r\n") {
		return "", false
	}
	p := filepath.FromSlash(text)
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return filepath.Clean(p), true
}

func sameDir(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil || !x.IsDir() {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// common is the repository's common Git directory: the administrative
// directory itself in the main checkout, the one its commondir file names in
// a linked worktree.
func (e *Engine) common() (string, error) {
	data, err := os.ReadFile(filepath.Join(e.admin, "commondir"))
	if os.IsNotExist(err) {
		return e.admin, nil
	}
	if err != nil {
		return "", err
	}
	common, ok := pointer(e.admin, string(data))
	if !ok {
		return "", fmt.Errorf("unsupported commondir file in %q", e.admin)
	}
	return common, nil
}

// skippedNames is how many skipped worktrees a warning names.
const skippedNames = 5

// SkippedWarning says which linked worktrees a scan of the checkout at root
// left out; it returns "" for none.
func SkippedWarning(root string, worktrees []string) string {
	if len(worktrees) == 0 {
		return ""
	}
	names := []string{}
	for _, p := range worktrees[:min(len(worktrees), skippedNames)] {
		names = append(names, strconv.Quote(p))
	}
	list := strings.Join(names, ", ")
	if more := len(worktrees) - len(names); more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	noun := "linked worktree"
	if len(worktrees) > 1 {
		noun += "s"
	}
	return fmt.Sprintf("skipped %s %s in the selection of %s; snapshots of this checkout never include another worktree's files", noun, list, root)
}
