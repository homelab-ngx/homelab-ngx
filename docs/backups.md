# Backups

A backup copies stacks and folders to its destinations on a schedule. A
restic destination keeps encrypted snapshots that the dashboard can browse
and restore. An S3 destination is a plain mirror of the data folders and
cannot be restored from the dashboard. A stack's manifest recommends the
folders worth copying, and can name a prepare unit that dumps its databases
first.

## What a run reads

1. The prepare units of the stacks in the backup run, so the dumps are
   fresh.
2. The daemon snapshots, read-only, each subvolume that holds a folder on
   a Cache or a Pool, and each subvolume nested under one.
3. The copy reads the snapshots. restic stores each stack as one snapshot
   with the same paths on every server: `/homelab/stack.json` (the stack's
   source, commit, variables and folder map) and `/stack/<folder>/`. A
   custom path keeps its own path. Folders on `/var` are read live.
4. When the run ends, in any way, the daemon deletes its snapshots.

Each snapshot is consistent on its own, as after a power cut. A database
and its write-ahead log in the same subvolume recover the way they do after
one. Snapshots of different subvolumes are taken one after another, not at
one instant. The host keeps no snapshot after a run; a restore comes from
the destination. A snapshot that can't be deleted raises
`snapshot-left:<array>`, and the daemon tries again after each run and at
start.

A stack whose state is on `/var` gets no snapshot. See
[storage.md](storage.md#where-app-data-can-live).

## The recovery kit

Adding a new restic destination makes a recovery kit: a text file with the
repository, the password and the logins for the storage behind it. Type a
password when you add the destination, or leave the field empty and the
server makes one (32 random bytes). A typed password has 12 to 128
characters, from letters, digits and `- _ . + = @ % : , /`, so the kit can
be read by a shell with `set -a; . kit.txt`.

```
# homelab-ngx backup recovery kit: offsite
# Without this repository location, credentials and password, the backup cannot be read.
RESTIC_REPOSITORY=s3:https://s3.example.com/bucket/homelab
RESTIC_PASSWORD=...
AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...
```

Backups don't run to the destination until you confirm the kit is saved.
Keep it off the server: in a password manager, or printed. To get it again,
use *Show Recovery Kit* on the destination or `homelab backup dest reveal <destination>
--kit`.

The kit is the only thing a new server needs to read the backup. Without
the password the backup can't be read by anyone, and there is no reset.
Lost logins for the storage can be made again in the storage provider's
account; the password can't.

### Changing the password

*Change Password* on a restic destination, or `homelab backup dest password
<destination>`, gives the repository a new password and shows the new kit.
It runs `restic key add`: the new password gets a key of its own and no
backup is rewritten. The old key stays, so the old kit still opens the
repository, and so does a stopped server that shares it. To read the new
password from stdin, pass `--password-stdin`; without it the server makes
one.

The change is refused while a backup, a repository check or a restore uses
the destination. The server does not remove old keys. If an old password
leaked, remove its key by hand: `restic key list` shows each key with the
host and user that added it, and `restic key remove <id>` removes one. A
key removed this way no longer opens the repository, from any kit.

## Restoring on a new server

This is the same after a lost disk, on a new machine, or to move to other
hardware.

1. Install homelab-ngx and create the storage pools the stacks will go on.
2. On the Overview, a server with no stacks and no destinations shows
   *Restore from a Backup*. It opens *Add Destination* with *Existing Backup*
   chosen (on a server that already has some, use *Add Destination* on the
   Backups page). Fill in the repository, password and logins from the kit,
   or use *Load Recovery Kit*. The form shows what the repository holds: per
   server, its name, number of stacks, last backup and core version.
3. Open the destination and pick the old server. To bring back its backups,
   notification channels, host settings, arrays and stack SSH deploy keys,
   restore its server settings first. The deploy keys let stacks from
   private repositories install.
4. Pick the stacks, or all of them, each at its latest snapshot or at an
   earlier one. Each stack is installed at the backup's commit, with its
   variables, and its folders are restored before it first starts. The
   folder list shows each folder's size and where it goes; change a target
   or skip a folder, such as a large media library that is still on disk.
   Stacks are restored one at a time, and a stack that fails doesn't stop
   the rest.

The same from the command line:

```bash
homelab backup dest add --existing --value-stdin offsite < recovery-kit.txt
homelab backup browse offsite
homelab backup restore-settings --all offsite <server-snapshot>
homelab backup restore --server <server> --all offsite
```

`homelab backup browse <destination> [server] [stack]` lists the servers,
their stacks and a stack's snapshots, and gives the snapshot ids the other
commands take. `homelab backup restore --plan` shows the folder list without
restoring anything.

The new server gets an id of its own and doesn't take over the old one's,
even when it restores its settings. Its backups go to the same repository
under the new id, and the old server's snapshots stay. See [One live server
per repository](#one-live-server-per-repository).

## Restoring an installed stack

Open the stack's snapshot on the destination and choose *Restore*, or run
`homelab backup restore-stack <destination> <snapshot>`. By default only the
data comes back: the stack stops, its folders are restored into a fresh
subvolume (a fresh folder on `/var`), and it starts again. Two options add
more:

- *Restore Settings* (`--restore-settings`) also restores the variables,
  links, added folders and egress.
- *Restore Version* (`--restore-version`) also puts the stack back on the
  backup's commit and nixpkgs revision.

Data from a newer commit of the stack than the one installed is refused
unless *Restore Version* is ticked, because an older stack may not read it.

The stack's state before the restore is kept as `<name>.old`. The stack page
shows "Previous copy from <date>, <size>" with *Swap Back* and *Remove*. A
stack with a previous copy can't be restored again until the copy is swapped
back or removed. If the restore fails, the old state stays in place.

## Restoring a custom path by hand

A custom path is a folder outside every stack. The dashboard lists its
snapshots but doesn't restore them. Restore one with restic over SSH, as
root. Load the destination's kit into the shell, find the snapshot and
restore it to a new folder:

```bash
set -a; . ./recovery-kit.txt; set +a
restic snapshots --tag homelab-ngx,path=/srv/photos
restic restore latest --tag homelab-ngx,path=/srv/photos --target /srv/restore
```

restic puts the files under the target at their full path, here
`/srv/restore/srv/photos`. Check them, then move them in place. When the
repository holds more than one server, add `--host <server-id>` (from
`homelab backup browse`) to pick the server's snapshot.

## Versions

A server restores backups written by the same or an older core. A
`stack.json` or server snapshot from a newer core, or a stack whose manifest
needs a newer core, is refused with "Update this server to core X.Y.Z or
later first". A new server installed from an older image updates core first
(Settings, or `homelab update core`), then restores.

## One live server per repository

Several servers can share one restic repository: a live one and the servers
it replaced. Each server's snapshots are kept by host, and the live server's
keep rules prune all of them. restic keeps the last snapshots of each period
that has one, so an old server's last backups stay.

Two live servers writing to one repository is not supported. Nothing detects
it, and their keep rules would prune each other's snapshots. Give each
running server its own repository.
