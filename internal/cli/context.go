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
		mainRoot := filepath.Dir(w.Common)
		if rel, err := filepath.Rel(filepath.Dir(mainRoot), w.Root); err == nil && !strings.HasPrefix(rel, "..") {
			opts.Worktree = filepath.ToSlash(rel)
		}
	}
	handovers, err := contextItems(w.Root, handoverFolder, writers, func(name string, head []byte, info fs.FileInfo) contextfile.Item {
		return contextfile.HandoverItem("", contextfile.ReadHandover(name, head, info.ModTime()))
	})
	if err != nil {
		return err
	}
	pages, err := contextItems(w.Root, learningFolder, writers, func(name string, head []byte, info fs.FileInfo) contextfile.Item {
		return contextfile.PageItem("", contextfile.ReadPage(name, head, info.ModTime()))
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

// contextItems reads the head of every Markdown file under root/folder.
// Symbolic links are skipped; a missing folder has no items.
func contextItems(root, folder string, writers map[string]string, read func(string, []byte, fs.FileInfo) contextfile.Item) ([]contextfile.Item, error) {
	var items []contextfile.Item
	err := filepath.WalkDir(filepath.Join(root, folder), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == filepath.Join(root, folder) {
				return fs.SkipAll
			}
			return err
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		head, err := readHead(path)
		if err != nil {
			return err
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

func readHead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, contextfile.HeadLimit)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return head[:n], nil
}
