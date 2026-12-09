# Storage

The host keeps its data on bcachefs arrays. An array is one bcachefs
filesystem, on one or more disks or partitions, and has one of two roles:

- a **Pool** holds bulk storage: media, photos, documents;
- a **Cache** holds the state of stacks, on an SSD or NVMe.

The role sets an array's defaults and where the Storage page lists it. It
restricts nothing: a stack's state can live on a Pool, and a path variable
can point into a Cache.

The system disk holds the image and `/var`. Boot, SSH, Tailscale and the
dashboard need only the system disk, so a broken array stops the stacks on
it and nothing else.

## Caches and Pools

Make one on the Storage page, or with `homelab storage create --role cache`
or `--role pool`. Only bcachefs makes an array.

A member is a whole disk or a partition that isn't mounted. On the system
disk, the ESP, the root and verity slots and `/var` are never offered. A
disk or partition that holds a filesystem is erased only after you type the
array's label.

A Cache keeps 1 copy of each file. A Pool keeps 2 on two or more disks, and
1 on a single disk. You can change the number when you make it. Every array
is made with lz4 compression. A Pool with SSDs and HDDs writes new data to
its SSDs, the fast disks, and moves it to its HDDs, the storage disks.

An HDD in a Cache and a Pool with 1 copy get a warning, and are not
refused. With 1 copy, a failed disk loses the array, and its backups are
what you restore from.

### Mount paths and labels

An array's mount path comes from its role and the lowest free number:
`/pool`, `/pool2` … `/pool9`, and `/cache`, `/cache2` … `/cache9`. It never
changes. The image ships these 18 folders on its read-only root, so a tenth
array of a role is refused (`no_mount_point`). While an array is not
mounted, its folder is on the read-only root, and nothing can write there.

Each array also has a label, "Pool", "Pool 2" or "Cache" unless you give
one. The label is for display only and can be changed at any time
(`homelab storage rename <array> <label>`). Path variables, backups and
the file browser use the mount path.

The daemon mounts an array itself, by its filesystem UUID, so a disk that
changes its device name doesn't matter. systemd can't mount a bcachefs that
spans several disks, so arrays are not in fstab.

A host from before roles had pools at `/var/mnt/<name>`. The update gave
each one the role Pool and the next mount path, in the order they were made,
and kept the old name as its label. Stored paths under `/var/mnt/<name>/`
were rewritten to the new path, and `/var/mnt/<name>` is left as a symlink to
it.

### Importing a bcachefs

The Storage page finds a bcachefs that no array records, on a disk or a
partition, and offers **Import** before **Erase**. On the command line,
`homelab storage status` lists it and `homelab storage import <uuid>
--role cache|pool` imports it.

You pick the role and the label. The filesystem keeps its own settings:
copies, compression, targets, disk labels, subvolumes and data. It gets the
next mount path of its role.

- A filesystem on several disks is imported only when all its members are
  present. A missing one is named, and nothing is mounted.
- An encrypted bcachefs is refused (`encrypted`).
- A Cache with an HDD among its members gets the HDD warning.

### Encryption

Encrypted arrays are not supported yet. The host can't unlock a bcachefs
from a TPM or over the network, and a passphrase at boot would stop an
unattended host. Import refuses an encrypted bcachefs.

### Partitions

A partition with another filesystem (ext4, xfs, btrfs, zfs) can be mounted
at `/var/mnt/<name>` from the Storage page's Advanced section, or with
`homelab storage partition-mount <device|uuid> [name]`. It shows in the file
browser. It is for copying files in a terminal and for restores from the
command line.

It never holds a stack's data. It can't be a member of an array while it
holds that filesystem, and it can't be the app-data folder. A path variable
can't point into it. A path variable that already pointed there keeps
working, and raises the warning `stack-path-on-partition:<stack>` until you
change it.

## The app-data folder

A stack's state is its whole folder: `root/` (the container's tree, its
`/var/lib` and its journal), `variables.age` and `net/`. The app-data
folder is where new stacks keep it, one bcachefs subvolume per stack:

```
/cache/appdata/            a plain folder
/cache/appdata/<stack>/    a subvolume: root/, variables.age, net/
```

The installer sets it by default. When at least 64 GiB of the system disk
is left after a 128 GiB `/var`, its plan step offers **Split the System
Disk**, which is picked first. The rest of the disk becomes a partition
that the daemon formats as a Cache labelled "Cache" at its first start. It
mounts it at `/cache` and sets the folder to `/cache/appdata` before any
stack starts. **Keep Everything on the System** gives `/var` the whole disk,
as before. If the first-start step fails, app data stays on `/var` and
`appdata-on-system` names the error.

On a host without the split, set it on the Storage page with **Set Up**, or
with `homelab storage appdata set <array> [folder]`. The folder defaults to
`appdata`. Set Up suggests a Cache, then a Pool when there is no Cache.

The folder applies to stacks added after it is set. A stack added before
keeps its state in `/var/lib/homelab/appdata/stacks/<stack>` until you
move it by hand (see [Moving a stack](#moving-a-stack)). While any stack is
there, the host raises the info problem `appdata-on-system`, and the
Storage page counts those stacks.

### How the daemon finds a stack's state

The daemon doesn't record where a stack's state is. Each time it needs it,
it looks in two places and takes the first that exists:

1. `/<app-data folder>/<stack>`, such as `/cache/appdata/immich`;
2. `/var/lib/homelab/appdata/stacks/<stack>`.

Only the stack's exact name matches, so a copy renamed to `<stack>.old` is
never used. `homelab stacks show <stack>` prints the path it found.

State is made only when a stack is added. A stack whose state is found
nowhere doesn't start and raises `stack-state-missing:<stack>`. It is never
given a new, empty folder.

### When the array is missing or read-only

A stack whose state is on an array that didn't mount at boot waits, and
shows **Waiting for `<array>`**. When the array mounts later, the waiting
stacks that start at boot start. Stacks on `/var` and on other arrays start
as usual.

When an array goes read-only after an error, the daemon stops the stacks
whose state is on it and raises `storage-readonly:<array>`. It doesn't
remount. Fix the filesystem, then start the stacks.

While a stack's state can't be read, a call that needs `variables.age` or
`root/` answers `storage_unavailable`.

The daemon also checks every array's health, every 6 hours by default and
at once when a mount changes. It raises `storage-missing`,
`storage-readonly`, `storage-degraded`, `storage-errors`, `storage-io` and
`storage-full` (a warning at 90 %, bad at 97 %), each also a notification. Settings › Storage sets how often it checks, from
1 to 24 hours, and how long an error or I/O warning stays after its counter
last rose, 1 day by default. A check reads every array's superblock, which
can wake a sleeping disk.

### Where app data can live

| App data on | Snapshot before backup | If the disk fails | Speed |
|---|---|---|---|
| A Cache | Yes | Its stacks stop. You restore them from a backup. | SSD |
| A Pool | Yes | Its stacks stop with its bulk data. A degraded Pool, or one in fsck, stops every stack on it. | HDD, or the fast disks while the data fits |
| A Cache, or a Pool, on 1 disk with 1 copy | Yes | No second copy. The backup is what you restore from. | |
| The system disk (`/var`) | No. Dumps run, then the files are read live. A SQLite file without a dump can be copied mid-write. | `/var` is the system disk, so nothing extra can break. | System disk |

Backups are in [backups.md](backups.md).

## Moving a stack

The product doesn't move a stack's state. You move it by hand, over SSH as
root, and the daemon finds it at its new place. These steps move `immich`
from `/var` to the app-data folder `/cache/appdata`:

1. Stop the stack: `homelab stacks stop immich`.
2. Make its subvolume: `bcachefs subvolume create /cache/appdata/immich`.
3. Copy its state, keeping owners, modes, hard links, ACLs and xattrs:

   ```bash
   rsync -aHAX --numeric-ids /var/lib/homelab/appdata/stacks/immich/ /cache/appdata/immich/
   ```

4. Rename the old copy, so it can't be used by mistake if the new one is
   lost: `mv /var/lib/homelab/appdata/stacks/immich
   /var/lib/homelab/appdata/stacks/immich.old`.
5. Start the stack with `homelab stacks start immich` and check it.
   `homelab stacks show immich` prints the new path.
6. Keep `immich.old` until the stack has run well and a backup has read
   it. Then delete it.

To undo it, stop the stack, rename `/cache/appdata/immich` to
`immich.new`, rename `immich.old` back to `immich`, and start the stack.

Make the target with `bcachefs subvolume create`, not `mkdir`. A stack in a
plain folder still runs, but its backup snapshots the whole subvolume that
holds the folder.

### Changing the app-data folder

The daemon only looks in the current app-data folder, so moving a stack to
another array means changing the folder for every stack in it. While any
stack has its state in the current folder, changing it is refused
(`appdata_in_use`, naming those stacks). To change it from
`/cache/appdata` to `/cache2/appdata`:

1. Stop every stack in `/cache/appdata`.
2. Make each one's subvolume in `/cache2/appdata`, and copy it with the
   rsync line above.
3. Rename the old folder: `mv /cache/appdata /cache/appdata.old`. The
   stacks now raise `stack-state-missing` until the next step.
4. Change the setting: `homelab storage appdata set /cache2`.
5. Start the stacks and check them.
6. Keep `/cache/appdata.old` until a backup has read the new copies.

To undo it before you delete anything, stop the stacks and rename
`/cache2/appdata` to `appdata.new`. Then rename `/cache/appdata.old` back,
set the folder to `/cache` again, and start the stacks.
