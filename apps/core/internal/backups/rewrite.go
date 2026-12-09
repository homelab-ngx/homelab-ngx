package backups

import (
	"context"
	"strings"

	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// RewritePaths moves the folder sources under from to to, when an array made
// before roles moves from /var/mnt/<name> to its mount path. A source that
// mirrored its host path at an s3 or rclone destination keeps the folder it
// had there (var/mnt/<name>/…), so the next run does not copy everything
// again to a new one. A stack's source follows its path variable, which the
// stacks rewrite; it keeps its folder at the destination the same way. Call
// it before the stacks rewrite theirs.
func (s *Service) RewritePaths(ctx context.Context, from, to string) error {
	rows, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return err
	}
	var folders []StackFolders
	for _, row := range rows {
		path, remote := row.Path, row.RemotePath
		switch row.Kind {
		case string(SourcePath):
			n, ok := storage.Rebase(row.Path, from, to)
			if !ok {
				continue
			}
			path = n
			if remote == nil {
				was := strings.TrimPrefix(row.Path, "/")
				remote = &was
			}
		case string(SourceStack):
			if remote != nil || s.stacks == nil {
				continue
			}
			if folders == nil {
				folders, err = s.stacks.BackupFolders(ctx)
				if err != nil {
					return err
				}
			}
			_, f, ok := findFolder(folders, row.Stack, row.Folder)
			if _, under := storage.Rebase(f.HostPath, from, to); !ok || !under {
				continue
			}
			was := strings.TrimPrefix(f.HostPath, "/")
			remote = &was
		default:
			continue
		}
		if err := s.q.UpdateBackupSourcePath(ctx, store.UpdateBackupSourcePathParams{Path: path, RemotePath: remote, ID: row.ID}); err != nil {
			return err
		}
		s.log.Info("backup source moved to the array's mount path", "backup", row.BackupID, "from", row.Path, "to", path)
	}
	s.mu.Lock()
	s.folders = nil
	s.mu.Unlock()
	return nil
}
