// Package doctor checks initialized local history without changing project state.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/SvatahLabs/git-local/internal/configtx"
	"github.com/SvatahLabs/git-local/internal/exclude"
	"github.com/SvatahLabs/git-local/internal/gitexec"
	"github.com/SvatahLabs/git-local/internal/guard"
	"github.com/SvatahLabs/git-local/internal/history"
	"github.com/SvatahLabs/git-local/internal/hook"
	"github.com/SvatahLabs/git-local/internal/overlay"
	"github.com/SvatahLabs/git-local/internal/restore"
	"github.com/SvatahLabs/git-local/internal/roles"
	"github.com/SvatahLabs/git-local/internal/secureblob"
	"github.com/SvatahLabs/git-local/internal/selection"
	"github.com/SvatahLabs/git-local/internal/storage"
	"github.com/SvatahLabs/git-local/internal/workspace"
)

type Finding struct {
	Check       string `json:"check"`
	Code        string `json:"code,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Severity    string `json:"severity"`
	Message     string `json:"message"`
	Action      string `json:"action,omitempty"`
}
type Report struct {
	SchemaVersion int       `json:"schemaVersion"`
	RepositoryID  string    `json:"repositoryId,omitempty"`
	WorkspaceID   string    `json:"workspaceId,omitempty"`
	Findings      []Finding `json:"findings"`
}

func (r Report) HasIssues() bool {
	for _, f := range r.Findings {
		if f.Severity == "error" {
			return true
		}
	}
	return false
}
func (r Report) Human() string {
	var out strings.Builder
	for _, f := range r.Findings {
		fmt.Fprintf(&out, "%s %s: %s\n", strings.ToUpper(f.Severity), f.Check, f.Message)
		if f.Action != "" {
			fmt.Fprintf(&out, "  Action: %s\n", f.Action)
		}
	}
	if !r.HasIssues() {
		out.WriteString("Doctor found no blocking issues.\n")
	}
	return out.String()
}
func (r Report) JSON() ([]byte, error) { return json.MarshalIndent(r, "", "  ") }

// maintenanceThreshold is the loose-object count at which doctor suggests
// git local maintenance.
const maintenanceThreshold = 10000

func (r *Report) add(check, severity, message, action string) {
	r.Findings = append(r.Findings, Finding{Check: check, Severity: severity, Message: message, Action: action})
}
func (r *Report) addWorkspace(id, code, message, action string) {
	r.Findings = append(r.Findings, Finding{Check: "workspace " + id, Code: code, WorkspaceID: id, Severity: "warning", Message: message, Action: action})
}

// Run returns a report even when an initialized store is malformed, so the CLI
// can give an actionable diagnosis. Cancellation remains an operation error.
func Run(ctx context.Context, r *gitexec.Runner, cwd string) (Report, error) {
	result := Report{SchemaVersion: 1, Findings: []Finding{}}
	if err := r.CheckCapabilities(ctx); err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		result.add("git", "error", err.Error(), "Install Git "+gitexec.MinimumGit+" or later and rerun git local doctor.")
		return result, nil
	}
	result.add("git", "ok", "required local Git behavior is available", "")
	// Pending journals are listed without a session, which an initialization
	// or encryption journal refuses, so every kind gets its next command.
	pending, pendingErr := configtx.PendingJournals(ctx, r, cwd)
	pendingReported := false
	reportPending := func() {
		pendingReported = true
		if pendingErr != nil {
			result.add("transactions", "error", pendingErr.Error(), "Inspect the transactions directory.")
			return
		}
		if len(pending) == 0 {
			result.add("transactions", "ok", "no unfinished transactions", "")
			return
		}
		for _, p := range pending {
			action, reason := p.Next()
			result.add("transaction "+p.ID, "error", "unfinished "+p.Kind+" transaction: "+reason, action)
		}
	}
	err := configtx.ReadDiagnostic(ctx, r, cwd, func(d configtx.DiagnosticState) error {
		result.RepositoryID = d.Workspace.RepositoryID
		result.WorkspaceID = d.Workspace.WorkspaceID
		result.add("configuration", "ok", "repository identity, workspace schema and isolated store configuration are valid", "")
		if d.InventoryErr != nil {
			result.add("workspaces", "error", d.InventoryErr.Error(), "Inspect worktree registrations and identity files; use git local init or workspace retire as appropriate.")
		} else {
			for _, w := range d.Workspaces {
				switch w.State {
				case "missing":
					result.addWorkspace(w.ID, "workspace-missing", "active workspace has no Git registration", "After removing its worktree, run git local workspace retire "+w.ID+" from an active checkout.")
				case "moved":
					result.addWorkspace(w.ID, "workspace-moved", "workspace root moved", "Run git local init from the moved checkout to reconcile its registration.")
				case "unavailable":
					result.addWorkspace(w.ID, "workspace-unavailable", "registered workspace is unavailable", "Restore access to that checkout before changing its selection.")
				}
			}
			result.add("workspaces", "ok", fmt.Sprintf("%d workspace records inspected", len(d.Workspaces)), "")
			message, unreadable := ignoreCaseMismatch(ctx, r, d.Workspaces)
			for _, problem := range unreadable {
				result.add("core.ignorecase", "warning", problem, "Check that Git can read that worktree's configuration (git -C <worktree> config --get core.ignorecase); doctor compared the other worktrees without it.")
			}
			if message != "" {
				result.add("core.ignorecase", "warning", message, "If a worktree overrides core.ignorecase, remove the override (git config --worktree --unset core.ignorecase, or the includeIf that sets it) or set the same value everywhere. Worktrees on case-sensitive and case-insensitive volumes legitimately differ: Git chose each value for its filesystem, so leave those alone; the block never ignores fewer files than a worktree selects.")
			}
		}
		reportPending()
		if d.PendingErr != nil && pendingErr == nil && len(pending) == 0 {
			result.add("transactions", "error", d.PendingErr.Error(), "Inspect the transactions directory.")
		}
		if d.JournalErr != nil {
			result.add("journals", "error", d.JournalErr.Error(), "Inspect unexpected transaction metadata; do not delete recovery records blindly.")
		}
		journalsHealthy := d.JournalErr == nil
		for _, j := range d.Journals {
			problem := j.Err
			if problem == nil && j.Kind == "restore" {
				problem = restore.InspectJournal(ctx, r, d.Workspace, d.Selection, d.ConfigDigest, j.ID, j.Completed, d.Sources)
			}
			var listErr *configtx.SeedListError
			if errors.As(problem, &listErr) {
				journalsHealthy = false
				result.add("journal "+j.ID, "error", problem.Error(), "Put the file list back if you have a copy; otherwise run git local recover "+j.ID+" --abandon.")
			} else if problem != nil {
				journalsHealthy = false
				result.add("journal "+j.ID, "error", problem.Error(), "Inspect this journal and its recovery ref before attempting recovery.")
			}
		}
		if d.OrphanErr != nil {
			result.add("seed file lists", "error", d.OrphanErr.Error(), "Inspect the transactions/seed-files directory.")
		}
		for _, orphan := range d.OrphanSeedLists {
			result.add("seed file lists", "warning", "seed file list "+orphan+" belongs to no seed journal (a seed stopped before writing its journal); it changed nothing", "Delete it: rm "+shellQuote(orphan))
		}
		if journalsHealthy {
			result.add("journals", "ok", fmt.Sprintf("%d transaction journals inspected", len(d.Journals)), "")
		}
		if d.ConfigErr != nil {
			result.add("exclusions", "error", d.ConfigErr.Error(), "Reconcile the managed info/exclude block and workspace selections manually.")
		} else {
			result.add("exclusions", "ok", "managed exclusions and workspace selection inputs are consistent", "")
		}
		if d.IgnoreErr != nil && d.IgnoreOutdated {
			result.add("selection and ignores", "error", d.IgnoreErr.Error(), "Run git local init to rewrite the managed ignore block an earlier release wrote.")
		} else if nested := new(selection.NestedError); errors.As(d.IgnoreErr, &nested) {
			result.add("selection and ignores", "error", d.IgnoreErr.Error(), "Nothing is saved until then. Run "+nested.Command()+"; if git status then lists the folder, add it to .gitignore or .git/info/exclude.")
		} else if d.IgnoreErr != nil {
			result.add("selection and ignores", "error", d.IgnoreErr.Error(), "Resolve selected path conflicts or overriding Git ignore rules before the next mutation.")
		} else {
			result.add("selection and ignores", "ok", "available active selections are safe and effectively ignored", "")
		}
		for _, warning := range d.IgnoreWarnings {
			result.add("selection and ignores", "warning", warning, "")
		}
		if err := reportRoles(ctx, r, &result, d); err != nil {
			return err
		}
		if d.IgnoreOutdated {
			result.add("selection and ignores", "warning", "managed ignore block is missing or was written by an earlier release: it may not ignore restore and seed staging files ("+exclude.StagePattern+"), or may not match core.ignorecase", "Run git local init, or any git local track or untrack, to rewrite the block.")
		}
		if stages, e := leftoverStages(ctx, r, d.Workspace); e != nil {
			result.add("staging files", "error", e.Error(), "Inspect the checkout for .gitlocal-tmp-* files.")
		} else {
			for _, stage := range stages {
				result.add("staging files", "warning", fmt.Sprintf("leftover restore or seed staging file %q may hold private content", stage), "Check for an unfinished transaction first (git local recover). Otherwise inspect the file and delete it; never commit it.")
			}
		}
		if orphans, e := restore.OrphanRefs(ctx, r, d.Workspace); e != nil {
			result.add("recovery refs", "error", e.Error(), "Inspect the history store's refs/gitlocal/recovery refs.")
		} else {
			for _, orphan := range orphans {
				if orphan.Quarantine != "" {
					result.add("recovery refs", "warning", fmt.Sprintf("recovery ref %s keeps the recovery snapshot of a restore whose journal an abandoned encryption migration quarantined in %s; it blocks a later encryption migration, and restoring an encrypted backup that contains it", orphan.Ref, orphan.Quarantine), "Keep it while you may need that restore's previous file versions; then run git local recover "+orphan.ID+" --abandon --discard-recovery.")
					continue
				}
				result.add("recovery refs", "warning", fmt.Sprintf("recovery ref %s has no journal: its restore stopped before writing one and changed no files; it blocks encryption migration", orphan.Ref), "Run git local recover "+orphan.ID+" --abandon.")
			}
		}
		owner, ownerErr := selection.InspectOwnership(ctx, r, d.Workspace.Root, d.Workspace.Admin)
		if ownerErr == nil {
			ownerErr = owner.Check(d.Selection)
		}
		if ownerErr != nil {
			result.add("main ownership", "error", ownerErr.Error(), "Untrack or exclude main-owned selected paths.")
		} else {
			result.add("main ownership", "ok", "main HEAD and index do not own the current selection", "")
		}
		if paths, correction, e := sensitiveKindMismatches(d.Workspace); e != nil {
			result.add("encryption", "error", e.Error(), "Inspect the sensitive-file policy.")
		} else {
			for _, problem := range paths {
				result.add("encryption", "error", problem+"; files it should cover were saved unencrypted, and snapshots that would save them are refused until the policy is corrected", "From the checkout root, run "+correction+" to encrypt them in every snapshot (add any other sensitive path you want). A path you untracked must be tracked again first. Keep the private store and its backups private until then.")
			}
		}
		storeErr := gitexec.ValidateStore(d.Workspace.Store)
		if storeErr != nil {
			result.add("history store", "error", storeErr.Error(), "Restore a supported private store configuration from a trusted backup.")
		}
		if storeErr == nil {
			if _, err := r.History(ctx, d.Workspace.Store, nil, "fsck", "--full", "--strict", "--no-reflogs", "--no-progress", "--no-dangling"); err != nil {
				result.add("objects", "error", err.Error(), "Inspect the private store and a trusted backup; do not prune objects automatically.")
			} else {
				result.add("objects", "ok", "private object graph passes Git integrity checks", "")
			}
			if stats, err := r.StoreStats(ctx, d.Workspace.Store); err != nil {
				result.add("store size", "error", err.Error(), "Inspect the private store.")
			} else {
				message := fmt.Sprintf("private store: %d loose objects (%d KiB), %d packed objects in %d packs (%d KiB)", stats.LooseObjects, stats.LooseBytes>>10, stats.PackedObjects, stats.Packs, stats.PackBytes>>10)
				if stats.LooseObjects >= maintenanceThreshold {
					result.add("store size", "warning", message, "Run git local maintenance to pack the store and delete objects no snapshot uses.")
				} else {
					result.add("store size", "ok", message, "")
				}
			}
			total := 0
			historyHealthy := true
			for _, id := range d.Sources {
				n, e := history.AuditWorkspaceLocked(ctx, r, d.Workspace, id)
				total += n
				if e != nil {
					historyHealthy = false
					result.add("history "+id, "error", e.Error(), "Inspect this workspace history and its private-store backup.")
				}
			}
			if historyHealthy && len(d.Sources) > 0 {
				result.add("history", "ok", fmt.Sprintf("%d user snapshots checked across %d workspaces", total, len(d.Sources)), "")
			}
		}
		if ownerErr == nil {
			if e := owner.Revalidate(ctx, r, d.Workspace.Root, d.Workspace.Admin); e != nil {
				result.add("main ownership", "error", e.Error(), "Retry after Git operations finish.")
			}
		}
		if e := d.Recheck(); e != nil {
			result.add("configuration", "error", e.Error(), "Retry after concurrent configuration changes finish.")
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		result.add("configuration", "error", err.Error(), "Run git local init for an incomplete initialization, or inspect schema and identity files before retrying.")
		if !pendingReported && (pendingErr != nil || len(pending) > 0) {
			reportPending()
		}
	}
	if err == nil {
		snapshot, e := configtx.LoadGuardSnapshot(ctx, r, cwd)
		if e != nil {
			action := "Inspect selection metadata and retry."
			if pendingErr == nil && len(pending) > 0 {
				// The guards stay blocked until the transaction is resolved.
				action, _ = pending[0].Next()
			}
			result.add("guards", "error", e.Error(), action)
		} else {
			hasOverlays, overlayErr := overlay.HasAny(ctx, snapshot.Common)
			if overlayErr != nil {
				result.add("overlays", "error", overlayErr.Error(), "Inspect overlay registrations before retrying.")
			} else if hasOverlays {
				if warnings, e := overlay.AuditInstallationWarnings(ctx, r, cwd, snapshot.Common); e != nil {
					result.add("overlays", "error", e.Error(), "Restore the required overlay filter, managed attributes and executable before staging or checking out files; git local init repairs the include, filter configuration and required key.")
				} else if len(warnings) > 0 {
					for _, warning := range warnings {
						result.add("overlays", "warning", warning, "Run git local init.")
					}
				} else {
					result.add("overlays", "ok", "active overlay filter installation is intact", "")
				}
				// Inspection needs an initialized worktree; its errors are
				// overlay status's to report.
				if statuses, e := overlay.Inspect(ctx, r, cwd); e == nil {
					for _, s := range statuses {
						if s.Adopted > 0 {
							result.add("overlays", "warning", fmt.Sprintf("overlay %s on %s is stale: %d of its %d hunks are already in %s", s.Name, s.Path, s.Adopted, s.Hunks, s.UpstreamRef), fmt.Sprintf("Save it again without them: git local overlay remove %s, edit %s to the local value you want, then git local overlay add %s -- %s.", s.Name, s.Path, s.Name, shellQuote(s.Path)))
						}
					}
				}
			}
			if len(snapshot.Selections) == 0 && !hasOverlays {
				return result, nil
			}
			status, e := hook.Inspect(ctx, r, cwd)
			if e != nil {
				result.add("guards", "error", e.Error(), "Inspect the configured hooks directory.")
			} else {
				for _, name := range []string{"pre-commit", "pre-push"} {
					if !status.Installed[name] {
						result.add("guards", "warning", name+" guard is not installed in the current hooks directory", "Run git local hook install.")
					} else if slices.Contains(status.Disabled, name) {
						result.add("guards", "warning", name+" guard is installed, but the hook file isn't executable, so Git skips it", "Run chmod +x on "+filepath.Join(status.Current, name)+".")
					}
				}
				if len(snapshot.Selections) > 0 {
					missing := []string{}
					for _, name := range []string{"post-commit", "post-checkout", "pre-rebase", "post-rewrite"} {
						if !status.Installed[name] {
							missing = append(missing, name)
						}
					}
					if len(missing) > 0 {
						result.add("automatic snapshots", "warning", "Git event hooks are missing: "+strings.Join(missing, ", "), "Run git local auto install; session-end hooks can also call git local commit --if-changed.")
					}
				}
				if len(status.Previous) > 0 {
					result.add("guards", "warning", "core.hooksPath changed; hooks remain at "+strings.Join(status.Previous, ", "), "Reinstall git-local hooks in the current hooks directory.")
				}
			}
			leaks, e := guard.AuditUpstream(ctx, r, cwd)
			if e != nil {
				result.add("upstream history", "error", e.Error(), "Inspect local branches with upstreams.")
			} else {
				for _, leak := range leaks {
					if leak.Staging {
						result.add("upstream history", "warning", fmt.Sprintf("restore or seed staging file %q occurs in commit %s", leak.Path, leak.Commit), "Rewrite the branch to remove the file before pushing.")
					} else if leak.OverlayName != "" {
						result.add("upstream history", "warning", fmt.Sprintf("overlay %q on %q occurs in commit %s (workspace %s)", leak.OverlayName, leak.Path, leak.Commit, leak.WorkspaceID), "Rewrite the branch to remove the overlay before pushing.")
					} else {
						result.add("upstream history", "warning", fmt.Sprintf("selected path %q occurs in commit %s (workspace %s)", leak.Path, leak.Commit, leak.WorkspaceID), "Rewrite the branch before pushing, or remove the selection if this path is intentionally mainline.")
					}
				}
			}
		}
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, nil
}

// sensitiveKindMismatches describes rules that don't protect what the checkout
// holds: a file rule naming a directory, or a rule spelled differently from the
// on-disk path. Earlier releases recorded both, which left the files stored as
// plaintext.
// The returned command corrects the policy: encrypt migrate with the policy's
// key and every rule's path as spelled on disk.
func sensitiveKindMismatches(w workspace.Context) ([]string, string, error) {
	common, err := storage.OpenDir(w.Common)
	if err != nil {
		return nil, "", err
	}
	defer common.Close()
	var policy secureblob.Policy
	if err := common.ReadJSON(secureblob.PolicyFile, &policy); errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	} else if err != nil {
		return nil, "", err
	}
	files, err := storage.OpenDir(w.Root)
	if err != nil {
		return nil, "", err
	}
	defer files.Close()
	var problems []string
	command := "git local encrypt migrate --key-file " + shellQuote(policy.KeyFile) + " --"
	for _, rule := range policy.Sensitive {
		if storage.ValidateSelectionPath(rule.Path) != nil {
			continue
		}
		if spelled := onDiskSpelling(files, rule.Path); spelled != "" {
			problems = append(problems, fmt.Sprintf("sensitive path %q is spelled %q on disk", rule.Path, spelled))
			command += " " + shellQuote(spelled)
			continue
		}
		command += " " + shellQuote(rule.Path)
		if rule.Kind != "file" {
			continue
		}
		if info, err := files.Lstat(filepath.FromSlash(rule.Path)); err == nil && info.IsDir() {
			problems = append(problems, fmt.Sprintf("sensitive path %q is recorded as a file but is a directory", rule.Path))
		}
	}
	return problems, command, nil
}

// ignoreCaseMismatch names the available worktrees and their core.ignorecase
// values when they disagree, and is empty when they agree. They share one
// managed ignore block, compiled for the setting of the worktree that last
// wrote it, so the others may ignore more than their selections (GL-131).
// A worktree whose value can't be read is left out of the comparison and
// described in unreadable, naming it; the finding is advisory, so that never
// stops the check or fails doctor.
func ignoreCaseMismatch(ctx context.Context, r *gitexec.Runner, workspaces []configtx.WorkspaceInfo) (message string, unreadable []string) {
	var values []string
	seen := map[bool]bool{}
	for _, w := range workspaces {
		if !w.Available {
			continue
		}
		ignoreCase, err := r.IgnoreCase(ctx, w.Root, w.Admin)
		if err != nil {
			unreadable = append(unreadable, fmt.Sprintf("could not read core.ignorecase in worktree %s: %v", w.Root, err))
			continue
		}
		seen[ignoreCase] = true
		values = append(values, fmt.Sprintf("%s: %t", w.Root, ignoreCase))
	}
	if len(seen) < 2 {
		return "", unreadable
	}
	slices.Sort(values)
	return "worktrees disagree on core.ignorecase (" + strings.Join(values, ", ") + "); they share one managed ignore block compiled for one setting, which in the others can ignore more files than are selected, never fewer", unreadable
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

// onDiskSpelling returns the checkout's spelling of path when some component
// exists only under a different alias spelling (case or normalization). It
// returns "" when the path matches exactly or doesn't exist.
func onDiskSpelling(files *storage.Dir, path string) string {
	parts := strings.Split(path, "/")
	spelled := make([]string, 0, len(parts))
	differs := false
	for i, part := range parts {
		entries, err := files.ReadDir(filepath.FromSlash(strings.Join(parts[:i], "/")))
		if err != nil {
			return ""
		}
		match := ""
		for _, entry := range entries {
			if entry.Name() == part {
				match = part
				break
			}
			if storage.AliasKey(entry.Name()) == storage.AliasKey(part) {
				match = entry.Name()
			}
		}
		if match == "" {
			return ""
		}
		differs = differs || match != part
		spelled = append(spelled, match)
		if match != part {
			// Keep reading below the on-disk spelling.
			parts[i] = match
		}
	}
	if !differs {
		return ""
	}
	return strings.Join(spelled, "/")
}

// leftoverStages lists untracked restore and seed staging files in this
// checkout, including ignored ones, which an interrupted operation can leave.
func leftoverStages(ctx context.Context, r *gitexec.Runner, w workspace.Context) ([]string, error) {
	// An ignore pattern rather than a pathspec: the runner forces literal
	// pathspecs, and only this pattern is applied, so ignored stages are listed.
	b, err := r.MainListing(ctx, w.Root, w.Admin, "ls-files", "-z", "--others", "--ignored", "--full-name", "--exclude="+exclude.StagePattern)
	if err != nil {
		return nil, err
	}
	var stages []string
	for _, name := range strings.Split(string(b), "\x00") {
		if name != "" {
			stages = append(stages, name)
		}
	}
	// A stage that was force-added is in the index, which is the riskier state.
	b, err = r.MainListing(ctx, w.Root, w.Admin, "ls-files", "-z", "--cached", "--full-name")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(string(b), "\x00") {
		if configtx.StagingPath(name) {
			stages = append(stages, name+" (staged in the index)")
		}
	}
	return stages, nil
}

// reportRoles checks the repository's context path roles: each role's path
// must be selected in the main checkout, and Git must track no mirrored path
// in any available worktree. A repository without roles gets no finding.
func reportRoles(ctx context.Context, r *gitexec.Runner, result *Report, d configtx.DiagnosticState) error {
	if d.RolesErr != nil {
		result.add("roles", "error", d.RolesErr.Error(), "Inspect "+roles.File+" in the gitlocal directory of the common Git directory; restore it from git local recover or a backup, or delete it to drop every role.")
		return nil
	}
	if len(d.Roles.Roles) == 0 {
		return nil
	}
	problems := 0
	for _, e := range d.Roles.Roles {
		if d.MainSelection == nil || !d.MainSelection.Selected(e.Path) {
			problems++
			result.add("roles", "warning", fmt.Sprintf("%s role on %q, which the main checkout doesn't select", e.Role, e.Path), "Track it in the main checkout (git local track "+shellQuote(e.Path)+"), or clear the role (git local role clear "+shellQuote(e.Path)+").")
		}
		if e.Role != roles.Mirrored {
			continue
		}
		for _, w := range d.Workspaces {
			if !w.Available || w.Root == "" || w.Admin == "" {
				continue
			}
			out, err := r.MainListing(ctx, w.Root, w.Admin, "ls-files", "-z", "--cached", "--", e.Path)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				problems++
				result.add("roles", "warning", fmt.Sprintf("could not check whether Git tracks mirrored path %q in worktree %s: %v", e.Path, w.Root, err), "")
				continue
			}
			if len(out) > 0 {
				problems++
				result.add("roles", "warning", fmt.Sprintf("mirrored path %q is tracked by Git in worktree %s", e.Path, w.Root), "Remove it from Git's index there (git rm -r --cached -- "+shellQuote(e.Path)+"), or clear its role; a tracked path is not a context path.")
			}
		}
	}
	if problems == 0 {
		result.add("roles", "ok", fmt.Sprintf("%d context path roles are selected in the main checkout and untracked by Git", len(d.Roles.Roles)), "")
	}
	return nil
}
