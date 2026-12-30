# Contributing

How to build, test and change homelab-ngx. `README.md` says what it is for
users.

## Layout

```
apps/core/          # Go daemon + CLI: cmd/ internal/ db/; api/ holds the emitted openapi.json
apps/backup-runner/ # the program a backup run starts: its own Go module, standard library only; runfile/ is its contract with the daemon
apps/dashboard/     # Svelte dashboard (SvelteKit SPA)
image/              # base/ is the mkosi definition (Arch), core/ the Live Extension's files (homelab-core)
nix/                # flake outputs, dev shells, pkgs/ (the packages and the Live Extension)
```

There are two Go modules:
- `homelab-ngx.com/core` (`apps/core`);
- `homelab-ngx.com/core/backup-runner` (`apps/backup-runner`, with its own
  `go.mod`).

Never add a `backup-runner` directory inside `apps/core`: Go would also look
for that package in the core module.

## Build and test

Work from the repo root. You need Nix with flakes. The dev shells run on
x86_64 Linux and on Apple silicon Macs; the image builds only on Linux.

- `make` lists the targets. The Makefile enters the Nix dev shell itself, so
  don't wrap it in `nix develop`.
- Scope a test run:
  - `make daemon-test PKG=./internal/x RUN=TestY`
  - `make dashboard-test FILE=src/lib/x.test.ts`
- For a command no target covers, use the shell from `apps/core`:
  `nix develop -c go test ./internal/x -run TestY`.
- The shell carries the repo's Go, sqlc, Node and the cgo toolchain `-race`
  needs.
- `make verify-changed` runs the checks the changed files call for.
  `make verify` runs all of them.
- `make image-check` boots the image in VMs and checks it end to end. Run it
  for anything that changes the image or the daemon's start. It needs KVM.
  Without KVM, push a branch and run the image check workflow on it (see
  "Releasing").
- `image/build.sh` reads Arch snapshot packages from `https://dl.homelab-ngx.com/arch`
  (`HOMELAB_ARCH_MIRROR`) with fallback to `archive.archlinux.org`; `scripts/sync-arch-mirror`
  populates the mirror.
- `scripts/run -- <cmd>` runs a long command and keeps its full output in a
  log under `~/.local/state/homelab/runs/`.
- `make image` and `make image-check` are heavy. Run them on a machine kept
  for building, not on a homelab host.
- They refuse to run on a host that runs homelab-daemon, unless
  `/var/lib/homelab/build-machine` marks it as kept for building.

### Update iets

[iets](https://github.com/homelab-ngx/iets) is our fork of a Nix client. The
Live Extension installs it as `/usr/bin/iets`, one static binary. For what it
does not do itself, it runs the Nix from the OS Image.

It also builds the Live Extension: `make core`, `make image` and a host that
builds its own update all run `image/core-extension.sh`, which runs
`iets build`. The dev shells, `make nix-check` and the workflows' own commands
still use Nix.

`flake.lock` holds the commit, under `nodes.iets.locked.rev`. To move it:

1. Run `nix flake update iets`. It takes the newest commit on the fork's
   `main`.
2. Check that `flake.lock` changed only under `iets`.
3. Run `nix build .#iets`, then `./result/bin/iets eval --expr '1 + 1'`.
4. Run `PATH="$PWD/result/bin:$PATH" make daemon-test PKG=./internal/stacks`.
   Without iets on `PATH`, these tests use Nix.
5. Run `nix build .#core-extension`. The build stops when the binary is not
   static, or does not run from the extension's `/usr/bin`.
6. Commit `flake.lock`, and name the new commit in the message.

The image check runs iets on a booted host, and checks that it reaches the OS
Image's Nix.

### Where iets is used

The product uses `iets` for each Nix command that iets can do: what the
daemon fetches, evaluates, builds and compares, and the build of the Live
Extension. Nix stays under it: the store, nix-daemon and the builds are Nix's.

This is a rule for the product's own code. `nix` stays on the host, and your
scripts, stacks and shells can run it. Development and CI also use Nix: the
dev shells, `make nix-check`, and the workflows' own commands.

`apps/core/internal/nixbuild/onlyiets_test.go` finds a direct Nix call that
was added to the Go code or `image/` by accident. A direct call on purpose is
fine: add it to the test's lists with the reason. The calls in them are:

- `nix-env` and `nix-collect-garbage` in the daemon. iets has no command for
  profiles or garbage collection.
- `nix-store --optimise` in a unit of the OS Image.
- The first build of iets itself, on a host that has none.

The image check adds, builds and updates a stack on a booted host. It fails
when the daemon fetches, locks, builds or compares with Nix itself. It does
not fail when iets hands a command to Nix.

The log of a stack update or build shows each Nix command before it runs, on a
line that starts with `run:`. When iets hands a command to Nix, a second line
shows the command that Nix gets. For a build, that line appears at once. For
the other commands, it appears when the command ends. The daemon redacts
arguments that look like secrets, and it never logs the environment. Run a new
iets command in `internal/stacks` through `runIets`, which writes these lines.

When iets does not work, there are three ways back:

- **By itself, per command.** Under `iets nix`, iets hands a command it does
  not support to the OS Image's Nix, with the same arguments.
- **Every fetch, evaluation and build of the stacks on a host.** Add
  `IETS_NIX_FALLBACK=always` to `/var/lib/homelab/daemon.env` and run
  `systemctl restart homelab-daemon`. `iets nix` then runs Nix before it reads
  anything. Remove the line to go back. `iets parse`, `iets diff` and
  `iets store query` have no such switch. When they fail, a draft is not
  checked before its build, an update lists no package changes, and the build
  tools of the stacks' base are not kept. `iets build`, which a host runs to
  build its own update, has no switch either.
- **In a Release.** Revert the commit that moved `flake.lock`, or the commits
  that call iets, and release the Live Extension. The store, the stacks'
  generations and their `flake.lock` files are Nix's own formats, so an older
  Live Extension reads them.

## Changing the code

- **The API is code-first (Huma).** An operation is a handler with its own Go
  types.
- Add it with `httpx.Register` at its scope (operator, read or control) in
  the feature package's `http.go`.
- Errors are `*httpx.Problem` (problem+json).
- **Schema changes** go in `apps/core/db/{migrations,queries}`. `metrics.db`
  is the one exception: its single table is created by `internal/metrics`.
  A migration follows the rule under "Database migrations".
- **After changing an operation or the SQL**, run `make gen` and commit its
  output with the change. `make gen-check` fails on drift.
- The output is `api/openapi.json`, `schema.gen.ts` and the sqlc `*.gen.go`.
- **Dashboard copy and type** follow these rules:
  - labels and values instead of sentences;
  - a fact with several values as a row of fields (the daemon sends fields, not a phrase);
  - explanations in the label's `Help`;
  - one font family.

  `src/ui-rules.test.ts` fails when a page grows past its word limits,
  `src/lib` builds a phrase outside errors and blockers, or markup uses
  `break-all`, a font size, mono or a fold outside the system. Cut the text
  instead of raising a limit. The dashboard is Svelte 5 with runes.
- **Dashboard data** is kept current by `src/lib/api/sync.ts`. It holds
  every query key, the three refresh speeds (`poll`) and what each change
  makes stale. A page calls `markStale(client, "stacks")` after an action.
  `src/sync-rules.test.ts` fails on a key, an interval or an invalidation
  written anywhere else.
- **Dependency hashes.** After changing `go.mod`/`go.sum` or
  `apps/dashboard/package-lock.json`, run
  `scripts/update-hashes.sh daemon|dashboard` on Linux. It refreshes
  `vendorHash` or `dashboardNpmDepsHash` in `nix/pkgs/homelab.nix` with
  `iets prefetch`, then builds the package. A failed download leaves the old
  hash in place. The first run compiles iets, unless your Nix store has it.
- **CLI automation.** Put `--json` before the command, and treat `warnings`
  as a successful local operation.
- Pipe secrets with `--value-stdin`; never put secret values in argv.
- **Stack manifests.** Version `"1.0"` is stable; see
  [docs/manifest.md](docs/manifest.md) before changing `manifest.schema.json`
  or `apps/core/internal/stacks/testdata/manifests/1/`.

**A Live Extension runs on older OS Images.** The OS Image and Live Extension
update independently, so a new Live Extension meets hosts on an older OS
Image. When the daemon uses something from the OS Image (a program, a unit, a
file), it treats its absence as that feature being unavailable and still
starts. When it cannot do without, raise the image level in one commit:

- add 1 to `HOMELAB_IMAGE_LEVEL` in `image/base/mkosi.finalize.chroot`;
- set `minImageLevel` in `nix/pkgs/core-extension.nix` to the new level;
- the first time the level goes above 0, set `minImage` there to the first
  released OS Image that has a level. OS Images from before the level read
  only that version.

Hosts then apply that Live Extension only on an OS Image of that level, and
install the OS Image first (both stay pending reboot until the host reboots).
The Live Extension does not build when `minImageLevel` is above the level in
the tree.

### Database migrations

An update that fails its health check is rolled back. The previous Live
Extension then opens a database that the newer one has migrated. A migration
must therefore leave a database that the newest release can still use:

- **A release only adds.** It can add a table, an index, a column with a
  default, or a key in stored JSON. It keeps the old form, writes both, and
  still reads the old one: after a rollback the older daemon writes only the old
  form, and the next update does not run the migration again.
- **A later release removes.** Rename, reshape or drop the old form only after
  a release that no longer reads it. This includes JSON inside a column.

State the result in the migration, on a line of its own:

```sql
-- +goose Up
-- Readable from: 68
ALTER TABLE routes ADD COLUMN note TEXT NOT NULL DEFAULT '';
```

The number is the oldest schema version whose release can use the database
after the migration. For a migration that only adds, use the schema version of
the newest release: `git ls-tree --name-only <tag> apps/core/db/migrations/`
lists its migrations. The daemon stores the highest number in the database, and
a rolled-back daemon reads it to decide what to do
([docs/rollback.md](docs/rollback.md)).

`internal/store/release_compat_test.go` checks the number against the release
tags. For each release that the number includes, it stores rows with that
release's schema and migrates them. It fails when one of that release's
queries no longer compiles, when a stored value has changed, or when a number
excludes the newest release. The rows are in
`internal/store/storetest/release_seed.sql`. When you add a table, a column or
a JSON key, add a value there. Give a new column of an existing table its value
in an `UPDATE` at the end of the file, because the older schema lacks the column.
For a new JSON type, add a
`storetest.SeedHas` line to the `release_seed_test.go` of its package.

The test cannot find a new unique index that refuses rows from the older
release, or a new value that the older release does not know. It covers only the
values in the `meta` table that the rows include. Check those by hand.

## Writing

This covers the README, the docs, issues and commit messages (the release
notes are made from them). Dashboard copy has its own, stricter rules, under
"Changing the code".

The reader runs a home server and has never seen this repo. Write to them
plainly:

- **Short sentences that state a fact.** "You" is the reader. "We" is the
  project, and only where the project made a choice.
- **What is true now, in the present tense.** Planned work goes under
  Roadmap and nowhere else.
- **A fact behind every adjective.** "Small" is followed by the size. When
  there is no fact, the adjective goes.
- **The limit next to the claim.** If a feature stops somewhere, the same
  paragraph says where.
- **One word for one thing.** A stack is always a stack.
- **Say it once.** A paragraph ends when its last fact is stated.
- **Headings name their subject** in a few words, in sentence case.
- **A list item is 23 words at most**, in a bulleted or a numbered list.
  What needs more is a paragraph.

Compare:

> homelab-ngx offers powerful, seamless updates that just work.

> An update is written to the other root slot. If it does not boot, the host
> starts the slot before.

> Stacks aren't just containers, they're a whole new way to run services.

> A stack is a repo with a flake and a manifest. It runs as its own NixOS
> system in a systemd-nspawn container.

The first of each pair could describe any project. These habits make text
read that way, so leave them out:

- praise without a measure: seamless, powerful, robust, modern, simply,
  effortless, "just works", "the best";
- "not just X, but Y", and three items in a row where the facts gave two;
- a last line that repeats the paragraph, or an opening that announces it;
- several hedges on one claim: say it, or say what is unknown;
- em dashes, emoji, exclamation marks, and a question as a heading.

### Commit subjects

A subject is `area: what is now true`, in lowercase, as a statement:

```
installer: an existing ESP needs 400 MB free
updates: no restart loop on a good version
```

The release notes are made from these subjects, so write each one for
someone who runs the OS and does not read the code. Every subject has an
area. The areas are `installer`, `image`, `updates`, `daemon`, `dashboard`,
`stacks`, `drafts`, `storage`, `backups` and `notifications`, and for work a
user never meets: `ci`, `image check`, `docs` and `CONTRIBUTING`. The notes
fold that second group under "Upkeep".

### Screenshots

The README's screenshots are in `docs/images`, each page in a light and a
dark file. `make screenshots` takes them from the demo, so they show a
made-up host. Run it after a change to a page they show.

### The demo

`make demo-serve` builds the dashboard in demo mode and serves it. In that
build a made-up host in the browser answers every call
(`apps/dashboard/src/demo`), and no other build contains that code. A push
to main publishes it (`.github/workflows/demo.yml`).

- `fetch.ts` has one handler for each GET in the daemon's API. The type
  check fails when the API changes and the demo did not.
- `host.ts` holds the host and the changes the demo acts out. Any other
  change answers `not_in_demo`.
- `make demo-check` loads every page of the demo in a browser and fails on
  an error.

## The image check

`make image-check` boots the images in `image/out` in QEMU and checks them in
19 steps. It is a Go test in `apps/core/internal/imagecheck`, behind the build
tag `imagecheck`.

It uses the newest three versions in `image/out`, or the ones `VERSIONS`
names. The first is installed, the second is the update to it, and the third
is installed broken to see the host fall back. With one version, steps 9 to 11
are left out. A version with a `homelab_<v>.image` file naming an earlier OS Image in
`image/out` has no OS Image of its own: the check installs that OS Image,
updates only the Live Extension in step 9, checks in steps 10 and 11 that no
OS Image is staged and a reboot keeps the new Live Extension on the same OS
Image, and leaves out `beside` and `under`.

The steps run in five scenarios. A scenario starts from fresh disks, or from
the snapshot another one saved: its disks, powered off, and the firmware's
variables.

| Scenario | Steps | Starts from |
| --- | --- | --- |
| `installer` | 1-3 | fresh disks; saves `installed` |
| `host` | 4-8 | `installed`; saves `configured` |
| `updates` | 9-12 | `configured` |
| `beside` | 13 | `installed` |
| `under` | 14-19 | fresh disks and firmware |

Make variables change a run:

- `ONLY=updates` runs that scenario, and first the ones whose snapshots it
  needs.
- `RESUME=1` keeps the snapshots, and starts from one made from the same image
  files.
- `JOBS=2` runs two scenarios at once, with twice the memory.
- `KEEP=1` leaves a failed scenario's VM running and prints the SSH command.
- `BUILD=1` adds step 12: the host builds an update from this commit, twice.
- `CPUS` and `MEM` (MiB) size each VM: 4 and 4096, or 6144 with `BUILD=1`.
- `NOVSOCK=1` is for a host without `/dev/vhost-vsock`: SSH then goes over a
  forwarded port.

The check reaches each VM's sshd over vsock, and counts the VM's boots by
QEMU's reset events. A boot is up when its SSH answers. A failed scenario
leaves its logs in `image/out/vm/logs/<scenario>`: a serial log per boot,
QEMU's log with the VM's events, and the VM's journal.

On a build machine with 16 cores (`CPUS=8 MEM=8192 JOBS=2`) a full run with
`BUILD=1` takes 23 minutes, 12 of them in step 11.

A release from before a feature has that part of a step left out, and the
last line lists what was. On the version under test, a missing feature fails
the run.

A run that passes writes `image/out/check-coverage`: the scenarios and steps
that ran, whether step 11 proved the fallback, and whether step 12 built an
update on the host. CI records this file with the commit.

## Releasing

Start a release from Actions > **release** > Run workflow on main with
version `X.Y.Z` (`gh workflow run release.yml --ref main -f version=X.Y.Z`).
Pushing an annotated or lightweight tag `vX.Y.Z` on main runs the same
workflow. If the check fails, nothing is uploaded and no tag is pushed.

Every release builds the Live Extension (`homelab-core`), and builds a new OS
Image only when the OS Image's inputs changed. `scripts/image-key` prints the
sha256 of `git ls-tree <commit> -- image/base image/build.sh`. Each OS Image
release publishes `/<version>/image` (naming itself) and `/<version>/image-key`
inside its signed `SHA256SUMS`. With the default `image=auto`, `release.yml`
compares the commit's key against the newest published OS Image's key.

When the keys match, the job runs `make core` (`image/build.sh --core`),
writes `image/out/homelab_<version>.image`, and checks the Live Extension on
the reused OS Image (`installer`, `host`, `updates`, no broken variant, no
`beside` or `under`). It uploads `core/homelab-core_<version>.raw`, `image`,
`SHA256SUMS` and `SHA256SUMS.gpg`, and leaves `/installer` pointing at the
newest OS Image's installer.

When the key changed, the previous image has no `image-key`, or you pass
`image=build` (`gh workflow run release.yml --ref main -f version=X.Y.Z -f image=build`),
the job runs `make image` and the VM check. It uploads the installer, UKI,
root, verity, manifest, core, `image` and `image-key`, and moves
`/installer` to `X.Y.Z`. Use `image=build` on `release.yml` only to publish a
new OS Image. To prove the step 11 fallback check without publishing an OS
Image, run `image-check.yml` on main with `-f image=build` and an empty `only`
input instead.

`release-check-scope` and `full_check=true` apply to image releases only. By
default an image release runs steps 1-10 and 14-19 (`ONLY=updates,under`),
installing and updating from the previous published image and booting
`X.Y.Z`'s own installer. The full check runs every step but 12. It
adds step 13 and the step 11 fallback checks, with the broken variant
`X.Y.Z.1`. It runs when the Arch snapshot, boot, initrd, repart, sysupdate
files, or `nix/pkgs/core-extension.nix` changed since the previous image
release, or when you pass `full_check=true`
(`gh workflow run release.yml --ref main -f version=X.Y.Z -f full_check=true`).
**Re-run failed jobs** reuses the original inputs; changing them needs a new
workflow dispatch.

The **image check** workflow (`.github/workflows/image-check.yml`) runs twice
a week on main, on pushes to main that change what it covers, and by hand as a
dry run without publishing or tagging. Its `paths` list the storage, stacks,
backups, update and build code, the API, the OS Image, the Nix files with
`flake.lock`, and the scripts the workflow runs.

- The scheduled run always builds an image and runs every step but 12.
- Push runs and manual runs default to `image=auto`. They reuse the newest
  published OS Image when the key matches, and build only the Live Extension.
  A pin moved in `flake.lock` does not change the key.
- `image=build` builds an image. So does an `only` that names `beside` or
  `under`.

A push does not cancel the check that is running. It waits, and a newer push
takes the place of the one waiting, whose run GitHub then shows as canceled.
Scheduled and manual runs never wait for another run. Runs on main fill the
Nix store and Arch build root caches that releases read.

To check a branch, run the workflow there: `gh workflow run image-check.yml
--ref <branch>`, with `-f only=updates,under`, `-f build=true` for step 12, or
`-f image=build` to force an image build.

A release does not boot the VMs again when the image check already passed on
main for exactly the same commit, updating from the same previous release, on
the same image (`self` for a new OS Image, or the reused OS Image version or
`self` for a Live Extension-only release), and ran at least the release's
scope. A check of a later commit does not count. The run's
`image-check-record` artifact says what it checked and what ran
(`.github/scripts/image-check-record`), and `.github/scripts/image-check-reuse`
compares it with the release. Without a match, the release's summary gives the
state of each run for the commit. The release still builds `X.Y.Z`, signs and
uploads it. Pass `rerun_check=true` to run the check anyway.

The **verify** workflow (`.github/workflows/verify.yml`) runs `make verify`
on every push to main. Each push keeps its own result: a later push does not
cancel the run.

`make sh-check` runs actionlint on the workflows, and shellcheck on the
scripts and the workflows' steps. It also runs `scripts/ci-triggers-test`,
which lists the workflows that each kind of push starts, and
`scripts/ci-scope-test`, which tests how a release chooses its scope and reuses
a check. `scripts/ci-cache-test` tests the run summary and cache cleanup.
When you change a workflow's `paths`, update `ci-triggers-test`.

The verify, image check, release and reproducible build jobs report cache
results and elapsed times on the run page. Download the same data as JSON
from the `ci-summary-<job>-<attempt>` artifacts. Sizes come from the Actions
cache inventory. An evicted entry can have a known restore time and no size.
Save times include packing the Arch build root. Another job can save the
same key first, so the time measures the attempt. Older tags can lack
cache outputs. Their reports mark missing results as unknown.

To estimate the time saved, compare successful runs on the same commit
and runner type. Match the build mode and VM scenarios. Compare a miss
with an exact hit. Include setup, restores and saves in both totals.
For the image jobs, setup already includes the restores.

Only main saves these caches. The comments in `verify.yml` and
`.github/actions/image-env/action.yml` describe the keys.
The **cache prune** workflow removes old entries after runs on main.
See `.github/scripts/cache-prune` for the limits. Preview the cleanup with
`gh workflow run cache-prune.yml --ref main`.

The **reproducible** workflow (`.github/workflows/reproducible.yml`) builds
the same commit on two separate runners weekly and on demand, and fails if
their `SHA256SUMS` differ. Pass `-f tag=vX.Y.Z` to rebuild a release tag on
two runners and check both against the published `SHA256SUMS` on
`dl.homelab-ngx.com`. A Live Extension-only tag builds only the Live Extension and is compared on
`homelab-core` and `image`.

The run on main also proves the image key. When main's key equals the
newest published image's key, it builds the image at that image's version
and fails unless the UKI, root and verity match the published sums. Such a
failure means the image's bytes depend on a file outside `image/base` and
`image/build.sh`: add that file to `scripts/image-key`, so a change to it
builds a new image.

When a release run fails after tagging or uploading, run it again with
**Re-run failed jobs**; never move a tag or take the next version number
for a workflow failure. Once `X.Y.Z` is uploaded, its files never change and
nothing is built again. A new attempt pushes the tag if it is missing, and
then `announce` runs. Each step of `announce` can run twice. On a Live
Extension-only release `announce` verifies the Live Extension and
the reused OS Image's signature; on an OS Image release it verifies the UKI. To announce an uploaded version outside its
run, run **release** by hand with that version.

The signed `SHA256SUMS` lists `/<version>/provenance`, which names the version
and the commit it was built from. Releases up to 0.8.7 have no such file.
`.github/scripts/release-tag` creates a missing tag only when the provenance
names the run's own commit. It stops when the tag is on another commit than
the provenance, or when an uploaded version has neither a tag nor provenance.
**Re-run failed jobs** keeps the commit of the first attempt; a new run on a
later commit of main cannot add the tag.

`.github/scripts/http-get` makes the release scripts' requests. Each try has a
time limit: 30 seconds for sums and lists, 5 minutes for the UKI, verity and
Live Extension, and 15 minutes for the installer and the root. It tries again
after a timeout, a broken connection, HTTP 408, 425, 429 or 5xx. Any other
error stops it at once.

`scripts/release-test` (part of `make sh-check`) stops a release at each point
between the upload and the installer link, and runs it again. It uses a
release server on localhost and a signing key of its own. Run it after a
change to the release scripts.

Nobody writes the release notes. `scripts/release-notes X.Y.Z` makes them
from the commit subjects since the release before and, on OS Image releases,
from the two OS Images' package lists. On a Live Extension-only release it
notes that the OS Image is unchanged and leaves out the Packages section. Run
it with `--to main` (and `--image <I>` for a Live Extension-only preview)
before tagging to read the notes the tag would get; a subject that reads badly
there is fixed in the next commit's subject, not in the notes. The workflow
also publishes `/changelog.json` (`scripts/release-notes --changelog-json`)
for the dashboard's Updates page and post-upgrade dialog.

## Knowledge

When a solved problem's reasoning can't be recovered from the code or the
tests, write it as a comment at the code it explains, in the same change.

Docs live in `README.md`, this file and `docs/`.

## Agent tools

The repo holds no agent instructions or tool settings. `AGENTS.md`,
`CLAUDE.md`, `.claude/` and their kind are gitignored, so keep yours outside
the repo or uncommitted.

`image/core/usr/share/homelab/agent` is product, not instructions for
contributors. The Live Extension ships it to the agents a user runs on the
host, and `apps/core/internal/hostcfg/agents.go` links it into their config
under `/etc`. Change it when a `homelab` command or a log's place changes. The
stack rules and the template it ships come from `apps/core/internal/drafts`.
