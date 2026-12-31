# Changelog

All notable changes to git-local. Versions follow `major.minor.patch`; a
rebuilt distributable always gets a new patch version.

## Unreleased

### Changed

- The agent-context commands (`role`, `sync`, `run`, `context`) are no
  longer experimental: their `--help` and the documentation drop the label.
  The known limitations listed for 1.1.0 still apply.
- The error for a repository inside a selected folder says that nothing was
  saved and names the `git local untrack` command that takes the folder out
  of the selection; `doctor` gives the same command.
- `git local commit -- <paths...>` refuses a path spelled differently than on
  disk (`Notes` for `notes`, on a file system that ignores case). It used to
  report success without saving the file.

### Fixed

- A problem in one selected folder, or in another worktree's selection, made
  `git local commit -- <paths...>` fail for paths that had nothing to do with
  it. It is now a warning, and only a problem with the named paths is an
  error. Such a commit also scans the whole selection once instead of up to
  four times. A commit without paths still fails.
- A linked worktree of the same repository inside a selected folder, such as
  one in `.claude/worktrees/` with `.claude` selected, stopped every snapshot,
  also in the repository's other worktrees. It is now skipped with a warning.
  Restore never writes into it or deletes from it. Other repositories inside a
  selected folder are still refused.
- A repository or worktree inside a mirrored folder made every
  `git local sync` fail. Sync now holds that folder, reports it as a conflict
  and carries the rest.

## 1.1.0 (2026-11-29)

Adds agent context: roles, sync, the session carrier (`git local run`) and
the briefing (`git local context`), for notes shared between a main checkout
and its linked worktrees. These commands are **experimental**: their
behavior, file formats and output may change in a later release. A
repository that sets no role behaves as in 1.0.0.

### Added (experimental)

- Repository-level roles for selected paths (`git local role set`, `role
  clear`, `role list`): `mirrored`, `main-only`, or the default
  `per-worktree`. Roles live in `roles.json` in the private state directory,
  change through a configuration journal that `git local recover` finishes or
  undoes, and survive adding and removing worktrees. `role set` refuses a path
  the main checkout doesn't select. `doctor` warns about a role on an
  unselected path and about a mirrored path Git tracks in any worktree. A
  repository without roles behaves as in 1.0.0. See
  [docs/agent-context.md](docs/agent-context.md).
- `git local sync`: from a linked worktree, a journaled three-way merge of
  mirrored paths with the main checkout. Both sides' insertions are kept;
  other clashes keep main's version and leave a `<file>.conflict-<workspace>-<n>`
  copy. Deletions and renames are carried; writes to main-only paths are
  listed, never carried. Files over 16 MiB, symbolic links, a file against a
  folder, file or folder names that differ only in case when either checkout
  ignores case, and files named like another label's conflict copy are
  reported as conflicts and left alone; the rest is carried. Each side that changed is snapshotted. An
  interrupted sync is finished or undone with `git local recover`.
  Conflicts don't change the exit status.
- `git local run -- <command>`: a carrier started from the user's shell. In a
  linked worktree it syncs both ways before the command starts, outbound
  only and with a snapshot every `--interval` (default 30s) while it runs,
  and both ways after it exits; in the main checkout it only snapshots.
  Signals that would end it go to the command (once for a Ctrl-C typed in
  the terminal; a signal ignored at start, as under `nohup`, stays ignored),
  and signals after the command exited don't cut the last sync; it exits
  with the command's status, prints a report and saves it as JSON under the
  workspace's `runs/` folder, naming the program without its arguments. One
  carrier per workspace.
- `git local run --attach [<checkout>...]`: a carrier for sessions it didn't
  start, such as a desktop app's worktree sessions. It carries the named
  checkouts until stopped, outbound only at start, every interval and at
  the stop, and inbound as well only after two quiet intervals, so it never
  writes under a live session. It stops carrying a worktree that is removed,
  carries a checkout named twice once, and skips one it can't attach with a
  warning. A user service (launchd, systemd) to keep it running isn't
  included yet.
- Front matter for handovers and learning pages (`topic`, `branch`,
  `worktree`, `status`, `kind`, `updated`; `area`, `updated`), with
  fallbacks for files that have none: the date from the file name, the title
  from the first heading, the branch from a recorded `Branch / HEAD` row, and
  `*-compact.md` counted as mechanical. See section 5 of the agent context
  page.
- `git local context [--branch <name>] [--all]`: a bounded index (8 KiB,
  120 lines) of the checkout's handovers and learning pages, the trust rule
  first: the current branch's handovers (authored before mechanical),
  recent authored ones of any branch and the learning index, each with its
  date and the writer of its last snapshot, on one line each whatever the
  front matter holds. Mechanical handovers of other branches, `archive/`
  folders and unreadable files are left out (the first two unless `--all`);
  a last line counts what was left out.
- `init --from main` into a linked worktree no longer refuses existing
  destination files under mirrored paths: identical files count as seeded
  (and keep the seed snapshot as their base), and a sync merges a different
  one against the seed snapshot, or carries one side, only when no line of
  either side would be lost and no edit main made since the seed is undone,
  even when the first sync couldn't carry the file; anything else, including
  a deletion on one side since the seed, becomes a conflict copy. The first
  sync refuses when the worktree's seed journal can't be read
  (`--ignore-seed-journal` goes on), and a symbolic-link folder in the way of
  the seed is named before anything is written. Files elsewhere
  in the selection still refuse.

### Fixed

- `git local backup push` and `backup restore` name an untrusted TLS
  certificate when Git uses a newer libcurl with GnuTLS (Ubuntu 26.04
  and later), which words it "SSL certificate verification failed:
  certificate signer not trusted". 1.0.0 reported only that the push or
  fetch failed.

### Upgrading from 1.0.0

- Replace the executable in every worktree and on every machine that shares
  a repository; there is no migration step. A repository that sets no role
  behaves as in 1.0.0.
- Going back to 1.0.0 after using the new commands has limits: while a role
  is set, 1.0.0's `init` and `backup push` refuse `roles.json`; journals of
  finished syncs and role changes make 1.0.0's `doctor` exit 3; and an
  unfinished sync or role change must be finished with 1.1.0's `recover`
  first. See
  [upgrade and downgrade](docs/install.md#upgrade-and-downgrade).

### Known limitations

The known limitations of 1.0.0 still apply (see
[1.0.0](#100-2026-10-19)). New in this release:

- **Exit status through `git`:** started as `git local run`, `git-local`
  runs as a child of `git`. A signal that reaches the `git` process (a kill
  to its process ID, or a Ctrl-C in the terminal) is passed on to
  `git-local`, which still stops the command, takes the last sync and saves
  the report; but `git` then re-raises the signal, so the shell sees 128
  plus the signal number instead of `run`'s status (143 instead of 0 after
  a SIGTERM stops `--attach`). Under `nohup`, a hangup makes `git` exit 128
  with "waitpid for git-local failed" while the command finishes normally.
  A script that needs the status should call `git-local run` directly.
- **Carrier:**
  - A session that changes a selected file while `run --attach` takes its
    first or last snapshot fails that snapshot ("captured file changed"). At
    the start the checkout is skipped (with one checkout, `--attach` exits
    3); at the stop the last sync is reported as failed and `--attach`
    exits 3. The snapshots in between treat the same error as harmless.
    When only some of the named checkouts can be attached, `--attach` exits
    0 after its warnings.
  - A last sync that waits for the repository lock (held by another
    git-local command) can't be stopped by more Ctrl-C, SIGTERM or SIGHUP;
    only SIGQUIT or SIGKILL end it. It finishes once the lock is free.
  - After two quiet intervals `--attach` syncs inbound. A session quiet for
    longer that then writes back a stale copy of a file can still replace an
    edit made in the main checkout; the earlier version stays in the history.
  - A signal sent to the whole process group (a background job, `timeout`,
    systemd) reaches the command twice. Only an ignored SIGHUP or SIGINT is
    kept ignored; an ignored SIGTERM isn't.
  - A Ctrl-C ends `run` with status 130 instead of re-raising SIGINT, so a
    calling shell doesn't see a signal death. A Ctrl-C between the first
    sync and the command's start still starts the command. A failed last
    sync turns the command's status 0 into 1.
  - The report keeps every snapshot ID and isn't saved once it passes
    1 MiB, so a long session at a short interval can lose its saved report.
  - On Windows only Ctrl-C stops `--attach`; closing its console or logging
    off ends it without a last sync. A user service that keeps `--attach`
    running isn't included.
  - On Windows, stop `--attach` before removing a worktree. If
    `git worktree remove` already failed with "Permission denied", Git has
    unregistered the worktree anyway: delete the leftover folder, and
    `--attach` ends once it is gone.
- **Briefing (`git local context`):**
  - A branch or worktree name longer than about 7.5 KiB pushes the header,
    and so the briefing, past the 8 KiB cap. `--json` output isn't capped.
  - Invisible format characters (zero-width space, soft hyphen, byte-order
    mark, tag characters) in names and titles aren't folded, so a title can
    hide text that an agent reads and a person doesn't see.
  - Front matter that starts with a byte-order mark or holds `#` comment
    lines is read as no front matter. An invalid `updated:` value sorts as
    empty instead of falling back to the file's date, and entries with the
    same date and kind are ordered by path.
  - Each learning page is read up to 1 MiB for its newest date, even when
    its front matter gives `updated:`, and there is no total read budget,
    so a large notes folder slows the briefing. An unreadable folder is
    counted as an unreadable file.
- **Windows:** the 1.0.0 Windows limitations are unchanged (unverified
  restore of read-only files and refusal of 8.3 short names, guards that
  don't resolve short names in staged paths, key-file protection defects,
  the lock taken during `deinit`), so Windows still isn't supported for
  sensitive-file or backup keys. The agent-context commands haven't been
  used on desktop Windows.

## 1.0.0 (2026-10-19)

The first release meant for general use. It replaces the 0.1.4 test builds.
Licensed under Apache-2.0; the Go module path is
`github.com/SvatahLabs/git-local` (the command stays `git local`).

### Supported platforms

- Release builds for macOS (Apple silicon and Intel), Linux and Windows
  (amd64 and arm64); each needs Git 2.50.1 or later. Building from source
  needs Go 1.26.9 or later: `go.mod` requires it (Go downloads it when the
  installed one is older, unless `GOTOOLCHAIN=local`, which then refuses),
  so builds include the fixes for GO-2026-6604 and the other Go 1.26.8
  advisories. Dependencies are at
  `golang.org/x/text` v0.41.0 (GO-2026-6629) and `golang.org/x/sys` v0.44.0
  (GO-2026-5024); neither advisory was reachable.
- Both Git ref backends, `files` and `reftable`: the CLI and deinit
  end-to-end tests run once with each.
- The test suite runs on macOS on Apple silicon. CI for Linux, macOS and
  Windows is configured but hasn't run yet.
- The Intel macOS build has only run under Rosetta on Apple silicon; the test
  suite hasn't run on an Intel Mac, so it's unqualified.
- Filesystems: tested on APFS and a Linux container's overlay filesystem;
  network filesystems aren't qualified. Durability rests on the flush calls
  git-local makes, not on a power-cut test. See
  [docs/limits.md](docs/limits.md#filesystems-and-durability).
- Windows is **experimental**: its builds are published but unqualified. Its
  tests pass in CI on GitHub's Windows Server runner, but it hasn't been used
  on desktop Windows, and the defects under Known limitations don't block the
  release. Don't rely on it for sensitive-file or backup keys.

### Upgrading from 0.1.4

- Upgrade every worktree and every machine that shares a repository at once,
  and don't downgrade afterwards. This version's managed `info/exclude` block
  starts with `.gitlocal-tmp-*`; once it rewrites the block (`init`, `track`,
  `untrack`), 0.1.4's `commit` fails with "managed ignore block was edited".
- Run `git local init` once in each repository: it migrates overlays installed
  by 0.1.4 and refreshes an outdated ignore block.
- Run `git local hook install` and `git local auto install` again after
  upgrading the binary, so the hooks call it and their managed blocks are
  current.
- `hook install` and `auto install` now refuse some hook setups that 0.1.4
  accepted (see Behavior changes). For a hooks directory inside a worktree
  (husky's `.husky`, `core.hooksPath=.githooks`), tracked hook files, or a
  hook that isn't a POSIX shell script, call `git local guard staged` and
  `git local guard push "$1"` (for snapshots, `git local commit --if-changed`)
  from your hooks instead; for a shared or global `core.hooksPath`, pass
  `--allow-shared-hooks-dir`.
- Backups made by 0.1.4 (archive format 1) are refused: they aren't bound to
  their ref. Make a new backup with `git local backup push` after upgrading.
- Snapshots whose metadata exceeds 1 MiB are written in a form 0.1.4 can't
  read.
- Seeding a worktree with a large selection keeps the seed's file list in
  `.git/gitlocal/transactions/seed-files/`, which 0.1.4 takes for an unknown
  pending transaction (it then refuses every command) and refuses in backups.
- If a sensitive-file policy from 0.1.4 recorded a directory as a file rule,
  or a sensitive path spelled differently from the file on disk (letter case
  or Unicode normalization), snapshots that would save the files it should
  cover are refused until you correct the policy with
  `git local encrypt migrate`; `git local doctor` prints the command.

### Behavior changes

- The macOS package identifier is `com.svatah.git-local` (0.1.4 used
  `org.gitlocal.cli`). Installing it replaces `/usr/local/bin/git-local`;
  `sudo pkgutil --forget org.gitlocal.cli` drops the old receipt.
- `status` and snapshots hash files in process and skip files whose content
  the previous snapshot already holds, instead of starting a Git process per
  selected file: `status` on 20,000 files went from about 400 s to seconds.
- On Linux and macOS, `status` and snapshots keep a stat cache in
  `.git/gitlocal/statcache/` (the size, mtime, ctime, inode, device and mode
  of each selected file with the blob ID hashed from it) and don't read a
  file again while all of them match and its timestamps weren't within the
  last moment before it was read; any doubt reads the file. Sensitive files,
  and every file on Windows, are always read. A hit also needs the file
  opened and read to be the one the cache describes. Entries for unselected
  or sensitive paths are never kept, and `encrypt enable` and `encrypt
  migrate` remove every workspace's cache, so no plaintext blob ID of a
  secret stays. Backups leave the cache out.
- A scoped snapshot (`commit -- <paths>`) after an `untrack` or `exclude`
  drops the no-longer-selected saved files instead of refusing until a full
  snapshot; earlier snapshots keep them. Older builds refuse to read such a
  snapshot, so upgrade every worktree together.

- `overlay add` and `doctor` refuse `core.autocrlf=input` as well as `true`
  (common as a macOS global setting), and `git local reset --hard` refuses in
  a repository with overlays while it is set; run
  `git config core.autocrlf false` in the repository.
- On Windows, 8.3-style short names (`PROGRA~1`) are refused in selections and
  restore paths.
- Exit codes follow the documented contract: 0 success, 1 failure, guard
  violation or cancellation, 2 invalid usage (including a mistyped subcommand
  or extra arguments), 3 conflict or recovery required, including a guard that
  can't check the repository; `auto watch` exits 3 after five snapshot
  conflicts in a row. SIGTERM and SIGHUP stop `auto watch` cleanly
  (exit 0); other commands exit 1 `canceled`.
- `show` and `diff` print at most 16 MiB; larger Git output that isn't a
  listing is refused with "Git output exceeded safety limit".
- HTTPS backup remotes use the credential helpers, `credential.useHttpPath`
  and `credential.username` (and their `credential.<url>.*` forms), and
  `http.sslCAInfo`, `http.sslCAPath` and `http.proxy` (and their
  `http.<url>.*` forms) from your global and system Git config; repository
  config is ignored, conditional includes (`includeIf`) are evaluated outside
  the repository, and redirects aren't followed.
- `hook install` and `auto install` refuse a hooks directory inside a worktree
  (for example husky's `.husky` or `core.hooksPath=.githooks`) and hook files
  Git tracks, and refuse a directory outside the repository, such as a shared
  or global `core.hooksPath`, unless `--allow-shared-hooks-dir` is given.
- They add their block to an existing hook only when its first line runs a
  POSIX shell (`sh`, `bash`, `dash`, `ksh`, `zsh`, `ash` or `mksh`, directly,
  through `busybox` or through `env`); any other hook, including one with no
  `#!` line, is refused. On Linux, `env` options or `NAME=value` assignments
  in that line need `env -S`. A hook disabled by removing its execute bits
  stays disabled, with a warning.

### Added

- `git local deinit` removes git-local from a repository and its worktrees
  (overlays, hooks, managed ignore and attribute blocks, the required filter,
  workspace identities) and keeps the private history unless you pass
  `--remove-history`. Every check that can refuse runs before its first
  change, and a rerun finishes an interrupted one; until it has, `init` in a
  worktree still holding an old identity refuses without creating anything
  and names `deinit`. The selected files stay ignored: deinit leaves the
  managed block's patterns as ordinary `.git/info/exclude` lines between
  `# kept by git local deinit` and `# end of lines kept by git local deinit`,
  so `git add -A` doesn't stage them and `git clean -fd` doesn't delete them;
  it warns that sensitive paths among them are no longer guarded.
  `deinit --unignore` removes them (also lines an earlier deinit kept) and
  warns about the sensitive paths; tracking a path again after a new `init`
  takes its kept lines back into the managed block.
- `git local maintenance` packs the private history store and deletes objects
  no snapshot or recovery ref uses; `doctor` reports the store's size. A
  snapshot also packs the store once it holds 6,700 loose objects or 256 MiB
  of them, so it no longer grows until every command slows down. Past those
  limits `status` and `log` print a one-line hint on stderr (not with
  `--json`); they never pack, and they count loose objects only up to the
  limit, so the check costs the same on any store.
- `git local encrypt migrate` corrects an existing sensitive-file policy with
  the same key.
- `doctor` warns when worktrees disagree on `core.ignorecase`, naming each
  worktree and its value: they share one managed ignore block, which then
  ignores more than is selected in some of them (never less). A worktree
  whose value can't be read gets its own warning; the rest are still
  compared.
- `git local recover <id> --abandon` gives up a transaction that can neither
  resume nor roll back, quarantining what it held.
- `overlay remove --workspace <uuid>` for overlays of retired worktrees.
- `hook install --allow-shared-hooks-dir` and
  `auto install --allow-shared-hooks-dir` install into a hooks directory
  outside the repository, such as a global `core.hooksPath`. A checkout in a
  repository git-local isn't initialized in is then silent; before, every
  checkout there warned "automatic event failed".
- Shell completion completes `git local …` as well as `git-local …` in bash,
  and in zsh with zsh's bundled `_git` completion or Git's own
  `git-completion.zsh`.
- `--version` shows the source commit of release builds.

### Fixed

About a hundred defects found in pre-release reviews, among them:

- Leaks: sensitive subdirectories of a tracked directory stored in plaintext;
  overlay content exported by `git archive`; staging files neither ignored nor
  guarded; guard misses of partially staged overlay patches.
- Recovery: every interrupted transaction (configuration, seed, restore,
  encryption migration, initialization) can be resumed, rolled back or
  abandoned without editing internal files, also a seed whose file list was
  lost; the messages name what blocks recovery and the way out. A seed
  stopped by a commit or another change to main in its worktree can be
  resumed or rolled back (it could only be abandoned).
- A `git local init` in another worktree while `deinit` removed the
  identity files that don't belong to the live state could lose its new
  identity once the private state was set aside, and so could a backup
  restore or `backup recover`. Init, backup restore and recover, and deinit
  now take `<common-git-dir>/gitlocal-identity.lock` for that step; deinit
  removes it last, and a command that waited for it stops and is run again
  (on POSIX; see Known limitations for Windows).
- `git local deinit --remove-history` left
  `<common-git-dir>/gitlocal-backup-restore.lock` in a repository restored
  from a backup. Deinit now removes it with the identity lock.
- Scale: large index and tree listings, large snapshot metadata, long exclude
  patterns, per-commit process spawning in guards and doctor, and restore
  time, which grew with the square of the restored file count and is now
  linear: each file's step re-checks that file and the cheap global state
  (main HEAD, branch and index file), everything is re-checked at each
  phase boundary and at the end, and main ownership whenever that state
  changed. The branch and both snapshot heads are read with Git only when a
  file that can change them changed (HEAD, the refs, the configuration, the
  private store's refs), which halves the Git processes per restored file. Restore and seeding no longer check each file against every path
  in the main index, so their time per file doesn't grow with the size of
  the mainline repository. Seeding no longer lists the main index and starts
  Git processes for each file, sensitive files and symlinks included, syncs
  each file's directory once, and reads the workspaces' configuration again
  only when it changed (a selection of thousands of rules made each file
  cost about 0.1 s); it is about six times faster.
- Seeding a worktree from a selection of more than a few thousand files
  failed ("configuration transaction exceeds metadata size limit"); a seed
  journal now keeps a long file list beside it, and every journal kind is
  written and read back with the same limit (encryption-migration journals
  were written without one and read back with 1 MiB).
- Backups: archives are bound to their ref, a backup made on another OS is no
  longer refused (tested only by simulation on POSIX), leftover private files
  no longer make backups unrestorable, HTTPS remotes authenticate, remote
  host checks canonicalize addresses, and a failed push or fetch names its
  cause (certificate, authentication, connection or proxy, or the remote's
  refusal) instead of one generic message, without printing credentials.
- Restore and seeding trust a file's unchanged stat only once its timestamp
  is at least 50 ms older than when it was read (2 s plus that margin for a
  timestamp with no sub-second part, as on FAT). Linux stamps files from a
  coarse kernel clock, so a same-size rewrite within the same tick (of
  `selection.json`, HEAD or the index) could go unseen until the next full
  check.
- Output limits: a Git command whose output passes its limit is stopped
  instead of running to the end, and `check-ignore` keeps a long ignore rule
  once rather than once per matching path.
- Security: `golang.org/x/text` is updated to v0.39.0; earlier versions could
  loop forever normalizing an invalid path name (GO-2026-5970).
- Platforms and layouts: relative and bare worktree layouts, shared and
  tracked hook directories, macOS case-insensitive key paths, `F_FULLFSYNC`
  for directory syncs.

### Known limitations

- Git 2.54 loses a reftable repository's refs when `git init
  --separate-git-dir` moves its Git directory: HEAD names
  `refs/heads/.invalid` and the commits are left dangling. `git local init`
  then fails in `git symbolic-ref`. Don't move a reftable repository's Git
  directory that way.
- **Windows** is experimental: its tests pass in CI on GitHub's Windows
  Server runner, but it hasn't been used on desktop Windows. Overlays need
  `core.autocrlf` off, which Git for Windows turns on. Restoring over or rolling back a read-only file, and refusing 8.3 short
  names (`PROGRA~1`, `NAME~1.EXT`) in selections and restore paths, are
  implemented but unverified there. The guards don't resolve short names in
  staged paths: on NTFS with 8.3 names enabled, `git add NOTES~1/secret` can
  stage a selected `notes-long/secret` past `guard staged` and `guard push`.
  Key-file protection has known defects: a new key file is restricted only
  after it is created, so another user can open it in between; loading doesn't
  refuse a key that other users can write or whose access list they can
  change; and keys created by earlier releases are refused on load with no fix
  offered. Until these are fixed, Windows isn't supported for sensitive-file
  or backup keys.
  A command that waits for the repository lock while `deinit` removes the
  private state takes the lock and goes on instead of stopping, and `deinit`
  then fails; a rerun finishes it. The same holds for an `init` that waits
  for the identity lock while `deinit` removes identities: it goes on (its
  identity is kept), and `<common-git-dir>/gitlocal-identity.lock` can be left
  behind; a rerun of `deinit` removes it.
- **Clock skew:** git-local trusts a file's unchanged timestamps only when
  they are more than a moment older than the local clock. On a filesystem
  whose clock runs behind this machine's (a network share, a WSL2 `/mnt/c`
  path, a Docker Desktop bind mount), a same-size rewrite made within one
  timestamp tick of an earlier reading can go unnoticed by restore's checks.
- **Restore** takes about a fifth of a second per restored file on a lightly
  loaded machine (it runs about a dozen Git processes per file, hashing and
  reading each file's content), also in a repository whose main index holds
  90,000 paths.
- **First snapshot** of a large selection takes about 8 ms per new file on
  Apple silicon, because each new file is flushed to disk separately: 25,000
  small files take about three minutes. Later snapshots write only changed
  files.
- **Seeding** a worktree takes about 12 ms per seeded file on a busy machine,
  most of it spent making each file durable.
- **Maintenance:** snapshots pack loose objects; run `git local maintenance`
  now and then to repack the store fully.
- **Limits:** see [docs/limits.md](docs/limits.md); among them managed ignore
  rules up to 256 KiB, restore and encryption-migration journals up to 16 MiB,
  configuration and seed journals up to 1 MiB (a seed's file list up to
  64 MiB beside its journal), `show`/`diff` output up to 16 MiB, and `log` up
  to 1,000 entries per call.
- Mixed `core.ignorecase` across worktrees over-ignores (never leaks).
- Binaries and the macOS installer aren't code-signed or notarized: macOS
  quarantines a download until `xattr -d com.apple.quarantine` clears it.
  `SHA256SUMS` and every artifact carry a GitHub artifact attestation
  (`gh attestation verify <file> --repo SvatahLabs/git-local`).
