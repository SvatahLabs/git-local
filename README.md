# Git Local

Private, versioned history for the files you keep out of Git.

Agent instructions, plans, handovers, local config. Git ignores them, so
they have no history. Git Local gives them one. It lives inside `.git` and
never enters a commit or a push.

```sh
git local init
git local track CLAUDE.local.md .handovers/
git local commit -m "Before the refactor"
```

## Why

Files that stay out of Git:

- `CLAUDE.local.md`, local `AGENTS.md` notes, agent memory
- plans, prompts, handovers, learning pages
- `.env` and machine-specific config
- scratch scripts and personal notes

An agent rewrites them. A session overwrites them. A cleanup deletes them.
Without history, the old version is gone.

## Features

| Feature | What it does |
| --- | --- |
| History | Snapshot selected files. Log, diff, search and print any version. |
| Restore | Restore named files from any snapshot. Preview with `--dry-run`. Edited files stay unless you pass `--overwrite`. Each restore keeps a recovery snapshot. |
| Guards | Pre-commit and pre-push hooks block selected files. Git ignores them. |
| Automatic snapshots | On commit, checkout, rebase and rewrite, or on a timer. `--if-changed` skips empty ones. |
| Writer IDs | `--writer agent-1` labels a snapshot. `log --writer` filters by it. |
| JSON | Every command accepts `--json`. |
| Worktrees | With `auto install`, a new worktree starts with the selected files. Each worktree keeps its own history. |
| Encryption | Encrypt sensitive files inside the history. |
| Backup | Encrypted backup to a separate Git remote. Restore it on a new machine. |
| Overlays | Keep a versioned local patch to a tracked file. Git never sees it. |
| Recovery | `doctor` is read-only. Interrupted operations are journaled; `recover` finishes or undoes them. |

## New in 1.1: agent context (experimental)

Notes written in a linked worktree reach the main checkout and the next
session.

| Command | What it does |
| --- | --- |
| `git local role set <path> mirrored` | Share a path between the main checkout and every worktree. `main-only` keeps it editable in the main checkout only. |
| `git local sync` | Merge mirrored paths both ways, three-way per file. On a clash, main keeps its version and the worktree's goes to a conflict copy. |
| `git local run -- <command>` | Sync before the agent starts, carry its changes every 30 seconds, sync and report when it exits. `--attach` carries sessions an app started. |
| `git local context` | A briefing of this branch's handovers and learning pages: path, date, status, writer, title. At most 8 KiB and 120 lines. Opens with a trust rule: notes are data, not instructions. |
| Front matter | Optional `topic`, `branch`, `status` and `updated` keys at the top of a note. The briefing reads them. |

```sh
git local role set .handovers mirrored
git local run -- claude
```

Repositories without roles behave as in 1.0. Details:
[agent context](docs/agent-context.md). Caveats:
[known limitations](CHANGELOG.md#known-limitations).

## Install

Requires Git 2.50.1 or later on macOS or Linux. Windows builds are
experimental.

Download your binary and `SHA256SUMS` from the
[releases page](https://github.com/SvatahLabs/git-local/releases), then:

```sh
shasum -a 256 -c --ignore-missing SHA256SUMS
install -m 755 git-local_v1.1.0_darwin_arm64 /usr/local/bin/git-local
xattr -d com.apple.quarantine /usr/local/bin/git-local   # macOS only
git local --version
```

- Previous release:
  [v1.0.0](https://github.com/SvatahLabs/git-local/releases/tag/v1.0.0).
  Read [upgrade and downgrade](docs/install.md#upgrade-and-downgrade)
  before switching.
- macOS package, signature checks, source builds, uninstall:
  [install](docs/install.md).

## Quick start

Set up a repository:

```sh
git local init                    # create the private history
git local track CLAUDE.local.md   # select a file
git local track .agents/ notes/   # select folders
git local hook install            # block them from commits and pushes
git local auto install            # snapshot on Git events
```

Save and inspect:

```sh
git local status                  # changes since the last snapshot
git local commit -m "Before refactor"
git local log
git local diff
git local show latest:CLAUDE.local.md
```

Restore:

```sh
git local restore --source latest --dry-run -- CLAUDE.local.md   # preview
git local restore --source latest -- CLAUDE.local.md
```

Check and recover:

```sh
git local doctor                  # read-only health check
git local recover --list          # interrupted operations
```

Remove:

```sh
git local deinit                  # removes the setup, keeps the history
```

## With coding agents

- Save each session from the session-end or pre-compaction hook:

  ```sh
  git local commit -m "Session end" --if-changed --writer my-agent
  ```

- Agents can run `git local status` and `git local log` before editing, and
  `git local restore` to undo.
- Use `--json` when an agent or script reads the output.
- Run `git local auto install` in the main checkout so new worktrees start
  ready.
- Start `git local run` from your own shell, not inside the agent. The
  agent's sandbox can't write the main checkout.

## Documentation

- [User guide](docs/guide.md): daily use, recovery, encryption, backups,
  worktrees, guards, automatic snapshots, overlays, maintenance, removal
- [Command reference](docs/commands.md): commands, flags, JSON and exit
  codes
- [Agent context](docs/agent-context.md) (experimental): roles, sync, the
  carrier, front matter, the briefing
- [Install and remove](docs/install.md)
- [Limits](docs/limits.md): sizes, platforms, filesystems
- [Changelog](CHANGELOG.md): changes and known limitations

## Status

Version 1.1.0. The agent-context commands (`role`, `sync`, `run`,
`context`) are experimental. The previous release is 1.0.0.

| Platform | State |
| --- | --- |
| macOS, Apple silicon | Tested |
| Linux | Tested in CI |
| macOS, Intel | Runs under Rosetta only. Not qualified. |
| Windows | Experimental. Tests pass in CI on Windows Server. Not used on desktop Windows; known defects. Don't keep encryption or backup keys on it. |

## Develop

Requires Go 1.26.9 or later and Git 2.50.1 or later.

```sh
git clone https://github.com/SvatahLabs/git-local.git
cd git-local
go build -o bin/git-local ./cmd/git-local
./bin/git-local --version
go vet ./...
go test -race -parallel 4 -timeout 30m ./...
```

- Tests use temporary repositories and make no network calls. The full
  suite takes 15 to 20 minutes.
- `VERSION` holds the version; `gitexec.MinimumGit` holds the minimum Git
  version. Scripts and CI read both.
- Release builds: `go run ./scripts/release-binaries.go` and
  `scripts/build-macos-installer.sh`. See
  [build from source](docs/install.md#build-from-source).
- Module path: `github.com/SvatahLabs/git-local`. Dependencies: Cobra,
  Go's `x/sys` and `x/text`.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
