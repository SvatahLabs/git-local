package configtx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/testutil"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

// roleFixture selects a context folder and a ledger file in the main checkout.
func roleFixture(t *testing.T) (*testutil.Repo, *gitexec.Runner, *workspace.Context) {
	t.Helper()
	r, g, w := fixture(t)
	r.Commit()
	write(t, r.Root, ".handovers/2026-11-28-a.md")
	write(t, r.Root, ".handovers/archive/old.md")
	write(t, r.Root, "ledger.md")
	if _, err := Change(context.Background(), g, r.Root, true, ".handovers", "ledger.md"); err != nil {
		t.Fatal(err)
	}
	return r, g, w
}

func rolesFile(t *testing.T, w *workspace.Context) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(w.Common, "gitlocal", roles.File))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRoleSetClearList(t *testing.T) {
	r, g, w := roleFixture(t)
	ctx := context.Background()
	if set, err := ReadRoles(ctx, g, r.Root); err != nil || len(set.Roles) != 0 {
		t.Fatal("fresh repository has roles", set, err)
	}
	result, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored)
	if err != nil || !result.Changed || result.TransactionID == "" || result.Entry != (roles.Entry{Path: ".handovers", Kind: "directory", Role: roles.Mirrored}) {
		t.Fatal(result, err)
	}
	if again, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil || again.Changed {
		t.Fatal("repeated set changed roles", again, err)
	}
	if result, err = SetRole(ctx, g, r.Root, "ledger.md", roles.MainOnly); err != nil || result.Entry.Kind != "file" || result.Entry.Path != "ledger.md" {
		t.Fatal(result, err)
	}
	set, err := ReadRoles(ctx, g, r.Root)
	want := []roles.Entry{{Path: ".handovers", Kind: "directory", Role: roles.Mirrored}, {Path: "ledger.md", Kind: "file", Role: roles.MainOnly}}
	if err != nil || !reflect.DeepEqual(set.Roles, want) {
		t.Fatal(set, err)
	}
	expected := "{\n  \"schemaVersion\": 1,\n  \"roles\": [\n    {\n      \"path\": \".handovers\",\n      \"kind\": \"directory\",\n      \"role\": \"mirrored\"\n    },\n    {\n      \"path\": \"ledger.md\",\n      \"kind\": \"file\",\n      \"role\": \"main-only\"\n    }\n  ]\n}\n"
	if got := string(rolesFile(t, w)); got != expected {
		t.Fatalf("roles.json:\n%s", got)
	}
	// Changing a role replaces it.
	if result, err = SetRole(ctx, g, r.Root, "ledger.md", roles.Mirrored); err != nil || !result.Changed {
		t.Fatal(result, err)
	}
	if result, err = ClearRole(ctx, g, r.Root, "ledger.md"); err != nil || !result.Changed || result.Entry.Role != "" {
		t.Fatal(result, err)
	}
	if result, err = ClearRole(ctx, g, r.Root, "ledger.md"); err != nil || result.Changed {
		t.Fatal("clearing a path without a role changed roles", result, err)
	}
	// Paths are relative to the invocation directory.
	if result, err = ClearRole(ctx, g, filepath.Join(r.Root, ".handovers"), "."); err != nil || !result.Changed || result.Path != ".handovers" {
		t.Fatal(result, err)
	}
	if data := rolesFile(t, w); data != nil {
		t.Fatalf("roles.json kept without roles: %s", data)
	}
	if pending, err := Pending(ctx, g, r.Root); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	completed, err := os.ReadDir(filepath.Join(w.Common, "gitlocal", "transactions", "completed"))
	if err != nil || len(completed) != 6 { // one track, five role changes
		t.Fatal("completed journals", len(completed), err)
	}
}

func TestRoleRefusesPathTheMainCheckoutDoesNotSelect(t *testing.T) {
	r, g, w := roleFixture(t)
	ctx := context.Background()
	write(t, r.Root, "other.md")
	if _, err := Change(ctx, g, r.Root, false, ".handovers/archive"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"other.md", ".handovers/archive", ".handovers/archive/old.md", "missing"} {
		if _, err := SetRole(ctx, g, r.Root, p, roles.Mirrored); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "not selected in the main checkout") {
			t.Fatal(p, err)
		}
	}
	if _, err := SetRole(ctx, g, r.Root, ".handovers", "shared"); err == nil {
		t.Fatal("invalid role accepted")
	}
	if data := rolesFile(t, w); data != nil {
		t.Fatalf("refused role wrote roles.json: %s", data)
	}
	// A role inside another role's directory is refused.
	if _, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRole(ctx, g, r.Root, ".handovers/2026-11-28-a.md", roles.MainOnly); err == nil || !strings.Contains(err.Error(), "inside the role") {
		t.Fatal("nested role accepted", err)
	}
}

func TestRolesSurviveWorktreeAddAndRemove(t *testing.T) {
	r, g, w := roleFixture(t)
	ctx := context.Background()
	if _, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil {
		t.Fatal(err)
	}
	before := rolesFile(t, w)
	linked := filepath.Join(testutil.TempDir(t), "linked")
	r.Git("worktree", "add", "-qb", "linked", linked)
	lw, err := workspace.Init(ctx, g, linked)
	if err != nil {
		t.Fatal(err)
	}
	set, err := ReadRoles(ctx, g, linked)
	if err != nil || len(set.Roles) != 1 || set.Roles[0].Path != ".handovers" {
		t.Fatal("worktree sees different roles", set, err)
	}
	// A worktree records roles in the main checkout's path space; the main
	// checkout's selection decides, not the worktree's (empty) one.
	if _, err = SetRole(ctx, g, linked, "ledger.md", roles.MainOnly); err != nil {
		t.Fatal(err)
	}
	r.Git("worktree", "remove", "--force", linked)
	if _, err = Retire(ctx, g, r.Root, lw.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	set, err = ReadRoles(ctx, g, r.Root)
	if err != nil || len(set.Roles) != 2 {
		t.Fatal("roles lost with the worktree", set, err)
	}
	if string(rolesFile(t, w)) == string(before) {
		t.Fatal("worktree role change not recorded")
	}
}

func TestRolesRecoverAfterInterruptedWrite(t *testing.T) {
	for _, at := range []string{"journal", "before-roles", "roles", "committed", "before-archive", "archived"} {
		for _, rollback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-rollback-%v", at, rollback), func(t *testing.T) {
				r, g, w := roleFixture(t)
				ctx := context.Background()
				stop := func(name string) error {
					if name == at {
						return errors.New("stop at " + name)
					}
					return nil
				}
				result, err := changeRole(ctx, g, r.Root, ".handovers", roles.Mirrored, stop)
				if err == nil || !strings.Contains(err.Error(), "git local recover "+result.TransactionID) {
					t.Fatal("fault missed", err)
				}
				// Every other change waits for the recovery (an archived journal
				// is no longer pending).
				if at != "archived" {
					if _, err = Change(ctx, g, r.Root, false, "ledger.md"); err == nil || !strings.Contains(err.Error(), result.TransactionID) {
						t.Fatal("selection change ran while a roles journal is pending", err)
					}
					if _, err = SetRole(ctx, g, r.Root, "ledger.md", roles.MainOnly); err == nil {
						t.Fatal("role change ran while a roles journal is pending")
					}
				}
				kind, err := TransactionKind(ctx, g, r.Root, result.TransactionID)
				if err != nil || kind != "config" {
					t.Fatal(kind, err)
				}
				committed := at == "committed" || at == "before-archive" || at == "archived"
				_, err = Recover(ctx, g, r.Root, result.TransactionID, rollback)
				if committed && rollback {
					if err == nil {
						t.Fatal("committed roles journal rolled back")
					}
					if _, err = Recover(ctx, g, r.Root, result.TransactionID, false); err != nil {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				set, err := ReadRoles(ctx, g, r.Root)
				if err != nil {
					t.Fatal(err)
				}
				if rollback && !committed {
					if len(set.Roles) != 0 || rolesFile(t, w) != nil {
						t.Fatal("rollback kept the role", set)
					}
				} else if len(set.Roles) != 1 || set.Roles[0].Role != roles.Mirrored {
					t.Fatal("resume lost the role", set)
				}
				if pending, err := Pending(ctx, g, r.Root); err != nil || len(pending) != 0 {
					t.Fatal(pending, err)
				}
			})
		}
	}
}

func TestRolesJournalRefusesEditsAndCanBeAbandoned(t *testing.T) {
	r, g, w := roleFixture(t)
	ctx := context.Background()
	stop := func(name string) error {
		if name == "journal" {
			return errors.New("stop")
		}
		return nil
	}
	result, err := changeRole(ctx, g, r.Root, ".handovers", roles.Mirrored, stop)
	if err == nil {
		t.Fatal("fault missed")
	}
	// An edited roles.json is neither overwritten nor rolled back.
	edited := []byte("{\"schemaVersion\":1,\"roles\":[]}\n")
	path := filepath.Join(w.Common, "gitlocal", roles.File)
	if err = os.WriteFile(path, edited, 0600); err != nil {
		t.Fatal(err)
	}
	for _, rollback := range []bool{false, true} {
		if _, err = Recover(ctx, g, r.Root, result.TransactionID, rollback); !errors.Is(err, storage.ErrConflict) {
			t.Fatal("recovery overwrote an edited roles.json", rollback, err)
		}
	}
	if string(rolesFile(t, w)) != string(edited) {
		t.Fatal("roles.json changed")
	}
	// A journal whose images were tampered with is rejected.
	journal := filepath.Join(w.Common, "gitlocal", "transactions", "config-"+result.TransactionID+".json")
	original, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(journal, []byte(strings.Replace(string(original), "\"operation\": \"role-set\"", "\"operation\": \"track\"", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Recover(ctx, g, r.Root, result.TransactionID, false); err == nil {
		t.Fatal("tampered roles journal accepted")
	}
	if err = os.WriteFile(journal, original, 0600); err != nil {
		t.Fatal(err)
	}
	abandoned, err := Abandon(ctx, g, r.Root, result.TransactionID)
	if err != nil || abandoned.Kind != "config" || abandoned.ExcludeRewritten {
		t.Fatal(abandoned, err)
	}
	if string(rolesFile(t, w)) != string(edited) {
		t.Fatal("abandon changed roles.json")
	}
	if pending, err := Pending(ctx, g, r.Root); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
}

func TestRolesAreRefusedWithoutAnInitializedMainCheckout(t *testing.T) {
	r := testutil.New(t)
	r.Commit()
	g, err := gitexec.New(r.RunnerEnv())
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx := context.Background()
	linked := filepath.Join(testutil.TempDir(t), "linked")
	r.Git("worktree", "add", "-qb", "linked", linked)
	if _, err = workspace.Init(ctx, g, linked); err != nil {
		t.Fatal(err)
	}
	write(t, linked, ".handovers/a.md")
	if _, err = Change(ctx, g, linked, true, ".handovers"); err != nil {
		t.Fatal(err)
	}
	if _, err = SetRole(ctx, g, linked, ".handovers", roles.Mirrored); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "main checkout's workspace") {
		t.Fatal(err)
	}
}

// GL-153 fix pass: a valid but non-canonical roles.json (compact, written by
// hand or by another tool) must not leave a journal that doctor, recover and
// abandon reject.
func TestRolesJournalAcceptsANonCanonicalRolesFile(t *testing.T) {
	for _, mode := range []string{"resume", "rollback", "abandon"} {
		t.Run(mode, func(t *testing.T) {
			r, g, w := roleFixture(t)
			ctx := context.Background()
			if _, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil {
				t.Fatal(err)
			}
			compact := []byte(`{"schemaVersion":1,"roles":[{"path":".handovers","kind":"directory","role":"mirrored"}]}`)
			if err := os.WriteFile(filepath.Join(w.Common, "gitlocal", roles.File), compact, 0600); err != nil {
				t.Fatal(err)
			}
			if result, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil || result.TransactionID != "" {
				t.Fatal("an unchanged role in a non-canonical file wrote a journal", result, err)
			}
			stop := func(name string) error {
				if name == "roles" {
					return errors.New("stop at " + name)
				}
				return nil
			}
			result, err := changeRole(ctx, g, r.Root, "ledger.md", roles.MainOnly, stop)
			if err == nil {
				t.Fatal("fault missed")
			}
			err = ReadDiagnostic(ctx, g, r.Root, func(d DiagnosticState) error {
				for _, j := range d.Journals {
					if j.Err != nil {
						return fmt.Errorf("doctor rejects journal %s: %w", j.ID, j.Err)
					}
				}
				return d.JournalErr
			})
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "abandon":
				_, err = Abandon(ctx, g, r.Root, result.TransactionID)
			default:
				_, err = Recover(ctx, g, r.Root, result.TransactionID, mode == "rollback")
			}
			if err != nil {
				t.Fatal(err)
			}
			set, err := ReadRoles(ctx, g, r.Root)
			if err != nil {
				t.Fatal(err)
			}
			want := 2
			if mode == "rollback" {
				want = 1
				if !reflect.DeepEqual(rolesFile(t, w), compact) {
					t.Fatalf("rollback didn't restore the file as it was: %s", rolesFile(t, w))
				}
			}
			if mode != "abandon" && len(set.Roles) != want {
				t.Fatal(set)
			}
		})
	}
}

// GL-153 fix pass: roles keep working after the repository folder moves; the
// main workspace is found by its identity, not the path recorded at init.
func TestRolesWorkAfterTheRepositoryMoves(t *testing.T) {
	r, g, _ := roleFixture(t)
	ctx := context.Background()
	if _, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(testutil.TempDir(t), "moved")
	if err := os.Rename(r.Root, moved); err != nil {
		t.Fatal(err)
	}
	r.Root = moved
	g2, err := gitexec.New(r.RunnerEnv())
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Close()
	if _, err = workspace.Init(ctx, g2, moved); err != nil {
		t.Fatal("init in the moved checkout", err)
	}
	if _, err = SetRole(ctx, g2, moved, "ledger.md", roles.MainOnly); err != nil {
		t.Fatal(err)
	}
	err = ReadDiagnostic(ctx, g2, moved, func(d DiagnosticState) error {
		if d.MainSelection == nil || !d.MainSelection.Selected(".handovers") {
			return errors.New("doctor can't find the main checkout's selection after the move")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// GL-153 fix pass: clearing a path inside another role's folder says so
// instead of reporting nothing changed.
func TestRoleClearInsideAnotherRoleIsRefused(t *testing.T) {
	r, g, _ := roleFixture(t)
	ctx := context.Background()
	if _, err := SetRole(ctx, g, r.Root, ".handovers", roles.Mirrored); err != nil {
		t.Fatal(err)
	}
	if _, err := ClearRole(ctx, g, r.Root, ".handovers/archive"); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), `inside ".handovers"`) {
		t.Fatal(err)
	}
	if result, err := ClearRole(ctx, g, r.Root, "ledger.md"); err != nil || result.TransactionID != "" {
		t.Fatal("clearing a path without a role", result, err)
	}
}
