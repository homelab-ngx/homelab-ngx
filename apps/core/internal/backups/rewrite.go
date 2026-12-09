package backups

import (
	"context"

	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// RewritePaths moves path backup sources under from to to, when an array made
// before roles moves from /var/mnt/<name> to its mount path. remote_path stays
// as stored: NULL follows the new host path at an s3 or rclone destination, and
// an explicit remote_path is kept. Stack sources follow their stack's rewritten
// path variables.
func (s *Service) RewritePaths(ctx context.Context, from, to string) error {
	rows, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Kind != string(SourcePath) {
			continue
		}
		path, ok := storage.Rebase(row.Path, from, to)
		if !ok {
			continue
		}
		if err := s.q.UpdateBackupSourcePath(ctx, store.UpdateBackupSourcePathParams{Path: path, ID: row.ID}); err != nil {
			return err
		}
		s.log.Info("backup source moved to the array's mount path", "backup", row.BackupID, "from", row.Path, "to", path)
	}
	s.mu.Lock()
	s.folders = nil
	s.mu.Unlock()
	return nil
}
