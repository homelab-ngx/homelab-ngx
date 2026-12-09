# Backups

A backup copies folders to its destinations on a schedule, with restic,
rclone or to S3. A stack's manifest recommends the folders worth copying,
and can name a prepare unit that dumps its databases first.

## What a run reads

1. The prepare units of the stacks in the backup run, so the dumps are
   fresh.
2. The daemon snapshots, read-only, each subvolume that holds a folder on
   a Cache or a Pool, and each subvolume nested under one.
3. The copy reads the snapshots at the folders' live paths, so restic
   records the paths it always has. Folders on `/var` are read live.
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

## Restoring one stack by hand

The dashboard has no restore yet. These steps restore one stack from a
restic destination, over SSH as root. The example restores the folder
`/cache/appdata/immich/root/var/lib/postgresql` of the stack `immich`,
backed up by the backup `nightly`.

Give restic the repository and its password. `homelab backup dest list`
shows the repository, and `homelab backup dest reveal <destination>` prints
the password. Export the credentials the destination uses as well, such as
`AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` for S3.

```bash
export RESTIC_REPOSITORY='s3:https://s3.example.com/bucket/homelab'
export RESTIC_PASSWORD="$(homelab backup dest reveal offsite)"
restic snapshots --tag backup=nightly
```

restic keeps one snapshot per folder, with the folder as its path.

1. Stop the stack: `homelab stacks stop immich`.
2. Restore the folder into a new place on the same array:

   ```bash
   restic restore latest --tag backup=nightly \
     --path /cache/appdata/immich/root/var/lib/postgresql --target /cache/restore
   ```

   restic puts the files under the target at their full path, here
   `/cache/restore/cache/appdata/immich/root/var/lib/postgresql`.

3. Make the stack's subvolume afresh and keep the old one under a new name:

   ```bash
   mv /cache/appdata/immich /cache/appdata/immich.old
   bcachefs subvolume create /cache/appdata/immich
   rsync -aHAX --numeric-ids /cache/appdata/immich.old/ /cache/appdata/immich/
   rsync -aHAX --numeric-ids --delete \
     /cache/restore/cache/appdata/immich/root/var/lib/postgresql/ \
     /cache/appdata/immich/root/var/lib/postgresql/
   ```

   The first copy keeps what the backup doesn't hold: `variables.age`,
   `net/` and the rest of `root/`. The second replaces the folder with the
   restored one.

4. Start the stack with `homelab stacks start immich` and check it.

Restore each folder the stack's backup holds the same way. Delete
`immich.old` and `/cache/restore` once the stack runs well.

For a stack on `/var`, step 3 uses `mkdir` in place of `bcachefs subvolume
create`, under `/var/lib/homelab/appdata/stacks/`. If the stack was moved
after the backup, restic has the old path: restore that path and copy it to
the new one.
