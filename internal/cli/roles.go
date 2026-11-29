package cli

import (
	"errors"
	"fmt"

	"github.com/SvatahLabs/git-local/internal/configtx"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/spf13/cobra"
)

// roleCommand manages the repository-level roles of context paths
// (experimental).
func roleCommand() *cobra.Command {
	command := &cobra.Command{Use: "role", Short: "Give selected context paths a repository-wide role (experimental)"}
	command.AddCommand(&cobra.Command{Use: "set <path> mirrored|main-only", Short: "Record a selected path's role for every worktree (experimental)",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 2 {
				return usageError{errors.New("provide one path and a role: mirrored or main-only")}
			}
			if !roles.ValidRole(args[1]) {
				return usageError{fmt.Errorf("role must be %s or %s", roles.Mirrored, roles.MainOnly)}
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			return inspectCommand(c, func(r *gitexec.Runner, cwd string) error {
				result, err := configtx.SetRole(c.Context(), r, cwd, args[0], args[1])
				return reportRole(c, result, err)
			})
		},
	})
	command.AddCommand(&cobra.Command{Use: "clear <path>", Short: "Remove a path's role; it becomes per-worktree again (experimental)",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usageError{errors.New("provide exactly one path")}
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			return inspectCommand(c, func(r *gitexec.Runner, cwd string) error {
				result, err := configtx.ClearRole(c.Context(), r, cwd, args[0])
				return reportRole(c, result, err)
			})
		},
	})
	command.AddCommand(&cobra.Command{Use: "list", Short: "List the repository's context path roles (experimental)", Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return inspectCommand(c, func(r *gitexec.Runner, cwd string) error {
				set, err := configtx.ReadRoles(c.Context(), r, cwd)
				if setJSON(c, map[string]any{"roles": set.Roles}) {
					return err
				}
				if err != nil {
					return err
				}
				if len(set.Roles) == 0 {
					_, err = fmt.Fprintln(c.OutOrStdout(), "No roles; every selected path is per-worktree.")
					return err
				}
				for _, e := range set.Roles {
					if _, err = fmt.Fprintf(c.OutOrStdout(), "%-10s %-9s %s\n", e.Role, e.Kind, e.Path); err != nil {
						return err
					}
				}
				return nil
			})
		},
	})
	return command
}

func reportRole(c *cobra.Command, result configtx.RoleResult, err error) error {
	role := result.Entry.Role
	if role == "" {
		role = roles.PerWorktree
	}
	if setJSON(c, map[string]any{"path": result.Path, "role": role, "kind": result.Entry.Kind, "changed": result.Changed, "transactionId": result.TransactionID}) {
		return err
	}
	if err != nil {
		return err
	}
	if !result.Changed {
		_, err = fmt.Fprintln(c.OutOrStdout(), "Roles unchanged.")
		return err
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "%s is now %s.\n", result.Path, role)
	return err
}
