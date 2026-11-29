# Installing and removing git-local

git-local is a single executable, `git-local`. Git finds it on `PATH`, so
`git local <command>` and `git-local <command>` are the same. It needs Git
2.50.1 or later; it doesn't need Go.

## Install a release binary

Each release has six CGO-free binaries (macOS, Linux and Windows on amd64 and
arm64) with a `release.json` manifest and a `SHA256SUMS` file. The Intel macOS
build has only run under Rosetta, so it isn't qualified yet. The Windows
builds are **experimental**: their tests pass in CI on Windows Server, but
they haven't been used on desktop Windows and have known defects, among them key-file protection, so don't keep sensitive-file or
backup keys on Windows; see the
[changelog](../CHANGELOG.md#known-limitations). Check the
download, then put it on `PATH` under the name `git-local` (`git-local.exe` on
Windows) with execute permission. `SHA256SUMS` lists every artifact, so
`--ignore-missing` skips the ones you didn't download:

```sh
shasum -a 256 -c --ignore-missing SHA256SUMS   # macOS; sha256sum -c --ignore-missing SHA256SUMS on Linux
install -m 755 git-local_v1.1.0_darwin_arm64 /usr/local/bin/git-local
git local --version
```

`--version` names the release and the source commit it was built from.

Every release stays on its own page. To install 1.0.0 instead (it lacks the
experimental agent-context commands), take the files from the
[v1.0.0 release](https://github.com/SvatahLabs/git-local/releases/tag/v1.0.0)
and use the names they carry there, with `v1.0.0` in place of `v1.1.0` in
the commands on this page. Read [upgrade and
downgrade](#upgrade-and-downgrade) before moving a repository between them.

The binaries and the package aren't code-signed. What is signed is the
release's provenance: the release workflow attests `SHA256SUMS` and every
artifact it lists through GitHub artifact attestations (Sigstore, keyless),
so a checksum file that matches came from that workflow at the tagged
commit. Check it with the GitHub CLI before trusting the checksums:

```sh
gh attestation verify SHA256SUMS --repo SvatahLabs/git-local
gh attestation verify git-local_v1.1.0_darwin_arm64 --repo SvatahLabs/git-local
```

macOS marks a downloaded binary as quarantined, and Gatekeeper refuses an
unsigned one. After checking it, clear the attribute:

```sh
xattr -d com.apple.quarantine /usr/local/bin/git-local
```

## Install the macOS package

The macOS package installs a universal (Apple silicon and Intel) executable at
`/usr/local/bin/git-local`. It installs nothing else: no Git, no shell
configuration, no hooks, and it runs no repository commands.

```sh
shasum -a 256 -c GitLocal-1.1.0-macos-universal.pkg.sha256
pkgutil --payload-files GitLocal-1.1.0-macos-universal.pkg
sudo installer -pkg GitLocal-1.1.0-macos-universal.pkg -target /
git local --version
```

The package isn't signed or notarized; check it with `gh attestation verify`
as above, and open it from Finder with Control-click → Open, or install it
with `installer` as shown, which doesn't consult Gatekeeper. A later version
replaces it (package identifier `com.svatah.git-local`; test builds before
1.0 used `org.gitlocal.cli`). Use `git-local --help` for help: Git may route
`git local --help` to its manual-page lookup.

## Upgrade and downgrade

**From 1.0.0 to 1.1.0:** replace the executable; there is no migration step.
A repository set up by 1.0.0 keeps working as it did, and nothing changes
until you use the experimental commands (`role`, `sync`, `run`, `context`;
see [agent context](agent-context.md)). A repository that sets no role
behaves as in 1.0.0. As with any upgrade, use the same version in every
worktree and on every machine that shares a repository.

**From 1.1.0 back to 1.0.0:** a repository where the agent-context commands
never ran can go back as it is. Once they have run, 1.1.0 leaves state that
1.0.0 doesn't know:

- `roles.json` (while any role is set): 1.0.0's `init`, `init --from` and
  `backup push` refuse with "unknown or symlinked extension state
  roles.json" or "isn't part of a backup", and its `backup restore` refuses
  a backup made by 1.1.0 that holds roles. Clearing every role with 1.1.0's
  `git local role clear` removes the file.
- Journals of finished syncs and role changes (written by `sync`, by `run` in
  a linked worktree, with or without roles, and by `role set` and `role
  clear`): 1.0.0's `doctor` reports them as unknown or invalid journals and
  exits 3. They are records of finished work, not pending recovery; 1.1.0's
  `doctor` accepts them.
- An unfinished sync or role change: 1.0.0 doesn't know how to finish it and
  refuses commands that check for pending work. Run `git local recover
  --list` with 1.1.0 and finish or undo each one before going back.

Run reports (`runs/`) and sync bases in the private state are ignored by
1.0.0. With those limits, 1.0.0's `status`, `commit`, `log`, `diff`,
`restore`, `track`, `untrack` and `deinit` work in such a repository; files
under mirrored paths become ordinary per-worktree files again, and nothing is
carried until 1.1.0 runs `sync` again. Moving back to 1.1.0 later picks up
the roles and the sync state where they were.

## Build from source

With Go 1.26.9 or later, from a checkout:

```sh
go build -o bin/git-local ./cmd/git-local
./bin/git-local --version   # "dev", and the commit when Go recorded one
```

On Windows, build `bin/git-local.exe`.

Release artifacts come from two scripts; both take the version from the
`VERSION` file and refuse to overwrite an existing artifact, so a released
version is never rebuilt:

- `go run ./scripts/release-binaries.go` builds the six binaries into
  `dist/binaries/v<version>/` (`-host-only` builds only this machine's, `-out`
  picks another new directory) and smoke-tests the native one in a disposable
  repository with no Go on `PATH`. `-smoke-existing <dir>` repeats that check
  for a built directory after verifying its checksum.
- `scripts/build-macos-installer.sh` builds the macOS package into `dist/`
  (`GITLOCAL_DIST_DIR` changes that, `GITLOCAL_GO_BIN` names the Go binary).
- Pushing a `v<version>` tag runs `.github/workflows/release.yml` on macOS:
  it checks the tag against `VERSION`, runs both scripts, adds the package to
  `SHA256SUMS`, attests the artifacts and `SHA256SUMS`, and publishes a
  draft GitHub release. Tag only a commit whose CI run is green.

## Set up a checkout

Run `git local init` in each checkout you use (or `git local init --from
main` in a new linked worktree to seed it), then `git local track <path>` and
`git local commit -m <message>`. Opt in to the guards that keep selected files
out of mainline commits and pushes with `git local hook install`, and to
automatic snapshots with `git local auto install`. Teammates need nothing
unless they want their own local history. See the [user guide](guide.md).

## Remove git-local from a repository

```sh
git local deinit
```

`deinit` removes everything git-local added to the repository and its
worktrees: overlays (each file keeps its local content as an ordinary change),
the guard and snapshot hooks, the overlay filter and its include, the managed
blocks in `.git/info/attributes` and `.git/info/exclude`, and each worktree's
identity file. Afterwards Git behaves as if git-local was never installed,
even without the executable, except that the selected files stay ignored by
ordinary `.git/info/exclude` lines between `# kept by git local deinit` and
`# end of lines kept by git local deinit`; delete them, or run
`deinit --unignore` (also after an earlier deinit), to have Git see those files.

It keeps the private history and state as
`<git-common-dir>/gitlocal-removed-<id>`; delete that directory when you no
longer need it. `deinit --remove-history` deletes it instead, but refuses while
a quarantine or a restore recovery ref would be lost. `deinit` also refuses
while a transaction is pending, while an overlay's file holds changes the
overlay doesn't, or when an overlay belongs to a worktree that is missing.
Encryption and backup keys outside the repository are never touched. If
`deinit` is interrupted, run it again.

Run `deinit` before removing the executable: an overlay's filter, left
installed, makes Git fail on that file once `git-local` is gone.

## Remove the program

Delete `git-local` from `PATH`. For the macOS package:

```sh
sudo rm /usr/local/bin/git-local
sudo pkgutil --forget com.svatah.git-local
```

A package from before 1.0 left the receipt `org.gitlocal.cli`; forget it the
same way. `pkgutil --forget` only drops the installer receipt. Removing the program
doesn't remove any repository's local history; use `deinit` for that.
