package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/testutil"
)

// GL-153: role set, list and clear through the command line, in human and
// JSON form, and the refusal for a path the main checkout doesn't select.
func TestRoleCommands(t *testing.T) {
	t.Parallel()
	repo := testutil.New(t)
	repo.Commit()
	home := filepath.Join(repo.Root, "fixture-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	isolateHome(t, home)
	successful(t, repo.Root, "init")
	if err := os.MkdirAll(filepath.Join(repo.Root, ".handovers"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".handovers/a.md", "ledger.md", "other.md"} {
		if err := os.WriteFile(filepath.Join(repo.Root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	successful(t, repo.Root, "track", ".handovers", "ledger.md")
	if out := successful(t, repo.Root, "role", "list"); !strings.Contains(out, "No roles") {
		t.Fatal(out)
	}
	if out := successful(t, repo.Root, "role", "set", ".handovers", "mirrored"); !strings.Contains(out, ".handovers is now mirrored.") {
		t.Fatal(out)
	}
	var set struct {
		Data struct {
			Path, Role, Kind, TransactionID string
			Changed                         bool
		} `json:"data"`
	}
	out := successful(t, repo.Root, "role", "set", "ledger.md", "main-only", "--json")
	if err := json.Unmarshal([]byte(out), &set); err != nil || set.Data.Path != "ledger.md" || set.Data.Role != "main-only" || set.Data.Kind != "file" || !set.Data.Changed || set.Data.TransactionID == "" {
		t.Fatal(out, err)
	}
	if out = successful(t, repo.Root, "role", "set", "ledger.md", "main-only"); !strings.Contains(out, "Roles unchanged.") {
		t.Fatal(out)
	}
	if out = successful(t, repo.Root, "role", "list"); !strings.Contains(out, "mirrored   directory .handovers\n") || !strings.Contains(out, "main-only  file      ledger.md\n") {
		t.Fatalf("%q", out)
	}
	var list struct {
		Data struct {
			Roles []struct{ Path, Kind, Role string } `json:"roles"`
		} `json:"data"`
	}
	out = successful(t, repo.Root, "role", "list", "--json")
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Data.Roles) != 2 || list.Data.Roles[0].Path != ".handovers" || list.Data.Roles[1].Role != "main-only" {
		t.Fatal(out, err)
	}
	if code, _, diagnostic := callCLI(t, repo.Root, "role", "set", "other.md", "mirrored"); code == 0 || !strings.Contains(diagnostic, "not selected in the main checkout") {
		t.Fatal(code, diagnostic)
	}
	if code, _, _ := callCLI(t, repo.Root, "role", "set", "other.md", "shared"); code != 2 {
		t.Fatal("invalid role is not a usage error", code)
	}
	if out = successful(t, repo.Root, "role", "clear", "ledger.md"); !strings.Contains(out, "ledger.md is now per-worktree.") {
		t.Fatal(out)
	}
	successful(t, repo.Root, "role", "clear", ".handovers")
	if out = successful(t, repo.Root, "role", "list", "--json"); !strings.Contains(out, `"roles":[]`) && !strings.Contains(out, `"roles": []`) {
		t.Fatal(out)
	}
	if out = successful(t, repo.Root, "doctor"); strings.Contains(out, "roles") {
		t.Fatalf("doctor mentions roles in a repository without roles: %s", out)
	}
}
