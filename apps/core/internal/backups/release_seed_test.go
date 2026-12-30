package backups

import (
	"testing"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/store/storetest"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'backups'`, BackupSettings{})
	storetest.SeedHas(t, `SELECT json_group_array(json(config)) FROM backup_destinations`, []destConfig{})
	storetest.SeedHas(t, `SELECT servers FROM backup_destination_summaries`, []DestinationServerSummary{})
	storetest.SeedHas(t, `SELECT items FROM backup_previews`, []runfile.Item{})
	storetest.SeedHas(t, `SELECT steps FROM backup_runs`, []BackupRunStep{})
	storetest.SeedHas(t, `SELECT excludes FROM backup_sources WHERE kind = 'path'`, []Exclude{})
}
