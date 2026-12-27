package doctor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/configtx"
)

func TestDoctorReportsWorktreesAndRepositoriesInTheSelection(t *testing.T) {
	repo, r, _ := fixture(t)
	repo.Git("worktree", "add", "-q", "--detach", filepath.Join(repo.Root, "notes/w1"))
	result, err := Run(ctx, r, repo.Root)
	if err != nil {
		t.Fatal(err)
	}
	if result.HasIssues() || !has(result, "selection and ignores", "warning") || !strings.Contains(result.Human(), `skipped linked worktree "notes/w1"`) {
		t.Fatal(result.Human())
	}
	repo.Git("init", "-q", filepath.Join(repo.Root, "notes/it's"))
	if result, err = Run(ctx, r, repo.Root); err != nil {
		t.Fatal(err)
	}
	if !has(result, "selection and ignores", "error") || !strings.Contains(result.Human(), `Action: Nothing is saved until then. Run git -C `) || !strings.Contains(result.Human(), `local untrack 'notes/it'\''s'`) {
		t.Fatal(result.Human())
	}
	if _, err = configtx.Change(ctx, r, repo.Root, false, "notes/it's"); err != nil {
		t.Fatal(err)
	}
	if result, err = Run(ctx, r, repo.Root); err != nil || result.HasIssues() {
		t.Fatal(result.Human(), err)
	}
}
