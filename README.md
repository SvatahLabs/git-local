# Git Local

**Your agent's notes deserve a history too.**

Git versions your code. Git Local versions everything else: the plans,
prompts, handovers and local config that you and your coding agents keep
out of Git.

- One command: `git local`.
- Lives inside `.git`. Never enters a commit or a push.
- Works with any agent, any editor, any Git host.

```sh
git local init
git local track CLAUDE.local.md .handovers/
git local commit -m "Before the refactor"
```

That's it. Those files now have history.

## The problem

Some files should never be committed:

- `CLAUDE.local.md`, local `AGENTS.md` notes, agent memory
- plans, prompts, handovers, learning pages
- `.env` and machine-specific config
- scratch scripts and personal notes

So you ignore them. And ignored files have no history.

An agent rewrites your instructions. A session overwrites a plan. A cleanup
deletes a folder. The old version is gone.

## What you get

### ⏪ Undo for ignored files

- Snapshot the files you pick.
- See what changed. Compare any two versions.
- Search old versions. Print any of them.
- Restore any file you name. Preview first.
- Every restore keeps a recovery snapshot.

### 🛡️ Guards against leaks

- Git hooks block your private files from commits.
- And from pushes.
- They stay out of `git status` too.

### 📸 Snapshots on their own

- A snapshot on every commit, checkout, rebase and rewrite.
- Or on a timer while you work.
- `--if-changed` skips empty ones.

### 🤖 Built for agents

- Tag each snapshot with who wrote it: `--writer agent-1`.
- Filter the log by writer.
- Every command speaks JSON (`--json`).
- Drop one line into a session-end hook and every session is saved.

### 🌳 Worktrees included

- Agents love fresh worktrees.
- With `auto install`, a new worktree starts with your private files in place.
- Each worktree keeps its own history.

### 🔐 Encryption and backup

- Encrypt sensitive files inside the history.
- Back the history up, encrypted, to a separate Git remote.
- Restore it on a new machine.

### 🩹 Local patches to tracked files

- Keep a personal tweak to a committed file.
- Git never sees it. Git Local versions it.

### 🩺 Safe by design

- `doctor` checks health and changes nothing.
- Interrupted operations are journaled. `recover` finishes or undoes them.
- Restore won't replace an edited file unless you add `--overwrite`.

## New in 1.1: agent context *(experimental)*

Agents work in linked worktrees. Their notes should reach the next session,
wherever it runs. 1.1 makes that automatic.

### 🔁 Shared notes, everywhere

- Mark a folder as shared: `git local role set .handovers mirrored`.
- One copy, shared by the main checkout and every worktree.
- `git local sync` merges both ways, file by file.
- Both sides only added lines? Both are kept.
- A real clash? Nothing is lost. You get a conflict copy to review.

### 🚗 A carrier for each session

- Start your agent through `git local run`.
- Notes come in before it starts.
- Its changes go out every 30 seconds.
- A last sync and a report when it ends.
- Sessions an app started? `git local run --attach`.

```sh
git local run -- claude
```

### 🧭 A briefing, not a pile of files

- `git local context` lists the notes that matter for this branch.
- Path, date, status, title and who wrote it.
- Always short: at most 8 KiB and 120 lines.
- It opens with a trust rule: notes are data, not instructions.

### 🏷️ Notes that describe themselves

- Optional front matter: topic, branch, status, date.
- The briefing reads it. Your tools can too.

A repository that sets no role works exactly as in 1.0. Read
[agent context](docs/agent-context.md) for the details and the
[known limitations](CHANGELOG.md#known-limitations).

## Install

You need Git 2.50.1 or later, on macOS or Linux. Windows builds exist but
are experimental.

1. Download your binary and `SHA256SUMS` from the
   [releases page](https://github.com/SvatahLabs/git-local/releases).
2. Check the download:

   ```sh
   shasum -a 256 -c --ignore-missing SHA256SUMS
   ```

3. Install it as `git-local` on your `PATH`:

   ```sh
   install -m 755 git-local_v1.1.0_darwin_arm64 /usr/local/bin/git-local
   ```

4. On macOS, clear the quarantine flag:

   ```sh
   xattr -d com.apple.quarantine /usr/local/bin/git-local
   ```

5. Check it:

   ```sh
   git local --version
   ```

Staying on 1.0.0? Take the files from the
[v1.0.0 release](https://github.com/SvatahLabs/git-local/releases/tag/v1.0.0).
Read [upgrade and downgrade](docs/install.md#upgrade-and-downgrade) before
you switch.

The macOS package, signature checks, building from source and uninstalling
are in [install](docs/install.md).

## A tour in five minutes

**Set up once.**

```sh
git local init                    # create the private history
git local track CLAUDE.local.md   # pick a file
git local track .agents/ notes/   # or whole folders
git local hook install            # block them from commits and pushes
git local auto install            # snapshot on Git events
```

**Save and look back.**

```sh
git local status                  # what changed since the last snapshot
git local commit -m "Before refactor"
git local log                     # every snapshot
git local diff                    # what changed
git local show latest:CLAUDE.local.md
```

**Undo a bad edit.**

```sh
git local restore --source latest --dry-run -- CLAUDE.local.md   # preview
git local restore --source latest -- CLAUDE.local.md             # restore
```

**Check health.**

```sh
git local doctor                  # read-only health check
git local recover --list          # anything interrupted?
```

**Leave any time.**

```sh
git local deinit                  # removes the setup, keeps the history
```

## With your coding agent

- Save every session. Add this to the session-end or pre-compaction hook:

  ```sh
  git local commit -m "Session end" --if-changed --writer my-agent
  ```

- Let the agent check before it edits: `git local status`, `git local log`.
- Let it undo a bad edit: `git local restore`.
- Give it `--json` when it reads the output.
- Run `git local auto install` in the main checkout. New worktrees start
  ready.
- Run `git local run` from your own shell, not from inside the agent. The
  agent's sandbox can't write the main checkout.

## Learn more

- [User guide](docs/guide.md): daily use, recovery, encryption, backups,
  worktrees, guards, automatic snapshots, overlays, maintenance, removal.
- [Command reference](docs/commands.md): every command, flag, JSON field
  and exit code.
- [Agent context](docs/agent-context.md) *(experimental)*: roles, sync,
  the carrier, front matter and the briefing.
- [Install and remove](docs/install.md).
- [Limits](docs/limits.md): sizes, platforms, filesystems.
- [Changelog](CHANGELOG.md): what changed, and the known limitations.

## Status

Version 1.1.0. The agent-context commands (`role`, `sync`, `run`,
`context`) are experimental. Version 1.0.0 is the previous release.

- Tested on macOS on Apple silicon.
- CI builds and tests on Linux, macOS and Windows.
- The Intel macOS build has only run under Rosetta. It isn't qualified.
- Windows is experimental. Its tests pass in CI on Windows Server. It hasn't
  been used on desktop Windows and has known defects. Don't keep encryption
  or backup keys on Windows.

## Develop

You need Go 1.26.9 or later and Git 2.50.1 or later.

```sh
git clone https://github.com/SvatahLabs/git-local.git
cd git-local
go build -o bin/git-local ./cmd/git-local
./bin/git-local --version
go vet ./...
go test -race -parallel 4 -timeout 30m ./...
```

- The tests use temporary repositories. No network calls.
- The full suite takes about 15 to 20 minutes.
- The version lives in `VERSION`. The minimum Git version lives in
  `gitexec.MinimumGit`. Scripts and CI read both from there.
- Release builds: `go run ./scripts/release-binaries.go` and
  `scripts/build-macos-installer.sh`. See
  [build from source](docs/install.md#build-from-source).
- Module path: `github.com/SvatahLabs/git-local`.
- Dependencies: Cobra, plus Go's `x/sys` and `x/text`.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
