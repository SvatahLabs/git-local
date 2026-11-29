package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/SvatahLabs/git-local/internal/contextfile"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/history"
	"github.com/SvatahLabs/git-local/internal/workspace"
	"github.com/spf13/cobra"
)

// The folders a briefing reads (built-in context paths) and how many of the
// newest snapshots it searches for each file's last writer.
const (
	handoverFolder = ".handovers"
	learningFolder = "continuous-learning"
	writerScan     = 200
)

// contextCommand prints a bounded briefing of this checkout's handovers and
// learning pages (experimental).
func contextCommand() *cobra.Command {
	var branch string
	var all bool
	command := &cobra.Command{Use: "context [--branch <name>] [--all]",
		Short: "Print a bounded index of this checkout's handovers and learning pages (experimental)", Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return inspectCommand(c, func(r *gitexec.Runner, cwd string) error {
				return printBriefing(c, r, cwd, branch, all)
			})
		},
	}
	command.Flags().StringVar(&branch, "branch", "", "List this branch's handovers first (default: the current branch and worktree)")
	command.Flags().BoolVar(&all, "all", false, "Include other branches' mechanical handovers and archive/ folders, and lift the per-group counts (the cap still holds)")
	return command
}

func printBriefing(c *cobra.Command, r *gitexec.Runner, cwd, branch string, all bool) error {
	ctx := c.Context()
	var warnings []string
	writers, found, err := history.LastWriters(ctx, r, cwd, writerScan, func(path string) bool {
		return strings.HasPrefix(path, handoverFolder+"/") || strings.HasPrefix(path, learningFolder+"/")
	})
	w := &found
	if err != nil {
		warnings = append(warnings, "writers are unknown: "+err.Error())
		if w, err = workspace.Discover(ctx, r, cwd); err != nil {
			return err
		}
	}
	opts := contextfile.Options{Branch: strings.TrimPrefix(branch, "refs/heads/"), All: all}
	if branch == "" {
		opts.Branch = strings.TrimPrefix(w.Branch, "refs/heads/")
		// A linked worktree is one session's checkout; the main checkout
		// switches branches, so there only the branch scopes the briefing.
		mainRoot := filepath.Dir(w.Common)
		if rel, err := filepath.Rel(filepath.Dir(mainRoot), w.Root); err == nil && !strings.HasPrefix(rel, "..") && filepath.Clean(w.Admin) != filepath.Clean(w.Common) {
			opts.Worktree = filepath.ToSlash(rel)
		}
	}
	handovers, err := contextItems(w.Root, handoverFolder, contextfile.HeadLimit, writers, &opts.Unreadable, func(name string, head []byte, info fs.FileInfo) contextfile.Item {
		return contextfile.HandoverItem("", contextfile.ReadHandover(name, head, info.ModTime()))
	})
	if err != nil {
		return err
	}
	// A learning page's date is its newest updated: line, which may be past
	// the head.
	pages, err := contextItems(w.Root, learningFolder, contextfile.PageLimit, writers, &opts.Unreadable, func(name string, page []byte, info fs.FileInfo) contextfile.Item {
		return contextfile.PageItem("", contextfile.ReadPage(name, page, info.ModTime()))
	})
	if err != nil {
		return err
	}
	briefing := contextfile.Build(handovers, pages, opts)
	briefing.Root = w.Root
	if !setJSON(c, briefing, warnings...) {
		for _, warning := range warnings {
			fmt.Fprintln(c.ErrOrStderr(), "warning:", warning)
		}
		_, err = io.WriteString(c.OutOrStdout(), briefing.Text)
	}
	return err
}

// contextItems reads up to limit bytes of every Markdown file under
// root/folder. Symbolic links are skipped; a missing folder has no items. A
// file or folder that vanished during the walk is skipped, and one that can't
// be read is skipped and counted in unreadable, so other sessions writing
// their notes never fail a briefing.
func contextItems(root, folder string, limit int, writers map[string]string, unreadable *int, read func(string, []byte, fs.FileInfo) contextfile.Item) ([]contextfile.Item, error) {
	var items []contextfile.Item
	skip := func(err error) {
		if !errors.Is(err, fs.ErrNotExist) {
			*unreadable++
		}
	}
	err := filepath.WalkDir(filepath.Join(root, folder), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			skip(err)
			if path == filepath.Join(root, folder) {
				return fs.SkipAll
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			skip(err)
			return nil
		}
		head, err := readHead(path, limit)
		if err != nil {
			skip(err)
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		item := read(entry.Name(), head, info)
		item.Path = filepath.ToSlash(rel)
		item.Archived = contextfile.Archived(item.Path)
		item.Writer = writers[item.Path]
		items = append(items, item)
		return nil
	})
	return items, err
}

func readHead(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() < int64(limit) {
		limit = int(info.Size()) + 1
	}
	head := make([]byte, limit)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return head[:n], nil
}
