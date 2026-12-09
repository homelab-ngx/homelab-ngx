package storage

import (
	"context"
	"path/filepath"

	"homelab-ngx.com/core/internal/storage/bcachefs"
)

// MountedArray describes one mounted bcachefs array for backup snapshotting.
type MountedArray struct {
	Mountpoint  string
	Role        string
	Label       string
	UsedPercent float64
}

// BcachefsMount returns the mounted bcachefs mountpoint path sits under, or ""
// if path is not on a mounted bcachefs filesystem.
func (s *Service) BcachefsMount(path string) string {
	return s.bc.BcachefsMount(Canonical(path))
}

// MountedArrays returns every currently mounted bcachefs filesystem paired with
// its recorded role, display label, and space usage when known.
func (s *Service) MountedArrays(ctx context.Context) []MountedArray {
	byMount := map[string]MountedArray{}
	for _, sp := range s.cfg.Current().Pools {
		mp := filepath.Clean(sp.MountedAt())
		byMount[mp] = MountedArray{
			Mountpoint: mp,
			Role:       sp.Role,
			Label:      arrayLabel(sp),
		}
	}
	mounts := s.bc.MountedBcachefs()
	out := make([]MountedArray, 0, len(mounts))
	for _, mp := range mounts {
		info, ok := byMount[mp]
		if !ok {
			info = MountedArray{Mountpoint: mp, Label: filepath.Base(mp)}
		}
		if u, err := s.bc.GetPoolUsage(ctx, mp); err == nil && u != nil {
			info.UsedPercent = u.UsedPercent
		}
		out = append(out, info)
	}
	return out
}

// ListSubvolumesRecursive lists all subvolumes on mountpoint, including nested
// subvolumes.
func (s *Service) ListSubvolumesRecursive(ctx context.Context, mountpoint string) ([]bcachefs.Subvolume, error) {
	return s.bc.ListSubvolumesRecursive(ctx, mountpoint)
}

// SnapshotSubvolume creates a bcachefs snapshot of src at dst.
func (s *Service) SnapshotSubvolume(ctx context.Context, src, dst string, readOnly bool) error {
	return s.bc.SnapshotSubvolume(ctx, src, dst, readOnly)
}

// DeleteSnapshot deletes a bcachefs run snapshot at path.
func (s *Service) DeleteSnapshot(ctx context.Context, path string) error {
	return s.bc.DeleteSnapshot(ctx, path)
}
