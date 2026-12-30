# The database after a rollback

The daemon keeps its settings, stacks, jobs and notifications in
`/var/lib/homelab-daemon/homelab.db`. A new Live Extension can change the
format of this database when it starts. The host puts the previous Live
Extension back when the new one does not answer, after an update or at boot.
The previous version then finds a database in the newer format.

## What the host does

Before the daemon changes the format, it copies the database to
`/var/lib/homelab-daemon/rollback/`. If the copy fails, for example because the
disk is full, the daemon does not change the database and does not start. The
host then puts the previous Live Extension back.

A daemon that finds a newer database does one of these:

| Database | Action | Notification |
| --- | --- | --- |
| Readable by this version | Uses it as it is | None; the daemon logs a warning |
| Not readable, earlier copy available | Restores the copy | Database restored after a rollback |
| Not readable, no copy restored | Starts on the newer database | Database is newer than the Live Extension |

The last case also applies when the restore fails, for example because the disk
is full. The daemon starts, because the host starts no stacks without it.

Before a restore, the daemon keeps the newer database as
`kept-schema<version>-<time>.db` in the same directory. It keeps the three
newest of these files.

At boot, the host puts the newer version back when the previous one does not
answer either. If the previous version ran for less than a minute, the newer
version takes back the database it had.

## What a restore loses

The restored database is from the moment before the update. Changes made after
that moment are not active. These can include settings, stacks you installed or
approved, routes, the dashboard password and SSH keys. The notification shows
the time.

After a failed update, that is the few minutes the new version ran. The host
can also put the previous Live Extension back at a later boot. The copy can
then be days or weeks old. Review your settings and stacks before you
continue.

A restore does not touch the data of your stacks, your Pools or your backups.

A stack that was updated after the copy was made does not start again after it
stops, or after a reboot. While it runs, the host refuses to restart it or to
reset its app data. Its installed system is newer than the restored
database records, and the grants could differ. Check the stack for updates, or
roll it back to another generation. A stack that keeps running uses the
restored network rules.

Jobs that were queued when the copy was made are marked Interrupted, because
the newer version can have run them already. Start them again if you still need
them. An unfinished stack install or update from that moment is dropped.

## Get the newer database back

A version that cannot read the newer database restores the earlier copy again.
First update to a Live Extension that is at least as new as the one that failed.
Then replace the database:

```bash
sudo -i
systemctl stop homelab-daemon
cd /var/lib/homelab-daemon
mkdir -p rollback/replaced
mv homelab.db* rollback/replaced/
install -m 0640 -g homelab-daemon rollback/kept-schema<version>-<time>.db homelab.db
systemctl start homelab-daemon
```

Jobs that were queued in the newer database run when the daemon starts.

This discards the changes made after the rollback. They remain in
`rollback/replaced/`; delete that directory when you no longer need it.

## When the copies are removed

After the daemon has run for 15 minutes, it removes all copies from before
updates except the latest. The latest stays until a later update replaces it,
because the host can put the previous version back at any boot.
