package storage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/storage/bcachefs"
)

const JobActionSubvolumeDelete = "storage.subvolume_delete"

var ErrSubvolumeBlocked = errors.New("cannot delete the subvolume")

type SubvolumeDeletePreview struct {
	Identity  string `json:"identity" doc:"Array and subvolume IDs at the time of the check."`
	NonEmpty  bool   `json:"non_empty"`
	Files     int64  `json:"files"`
	Bytes     int64  `json:"bytes" doc:"Sum of file sizes before compression."`
	Snapshots bool   `json:"snapshots"`
}

func (s *Service) UseSubvolumeChecks(stacks, backups func(context.Context, string) error) {
	s.stackCheck, s.backupCheck = stacks, backups
}

// Check the configured path itself as well as symlink aliases. A missing
// descendant still matters to a stopped stack or a scheduled backup.
func OverlapsSubvolume(target, path string) (bool, error) {
	if !filepath.IsAbs(path) {
		return false, fmt.Errorf("invalid directory path %q", path)
	}
	overlaps := func(p string) bool {
		return p == "/" || target == p || strings.HasPrefix(target, p+"/") || strings.HasPrefix(p, target+"/")
	}
	path = Canonical(filepath.Clean(path))
	if overlaps(path) {
		return true, nil
	}
	real, err := ResolveExisting(path)
	if err != nil {
		return false, err
	}
	return overlaps(real), nil
}

func (s *Service) checkSubvolumeMounts(mount, target string) error {
	f, err := os.Open(s.mountinfo)
	if err != nil {
		return err
	}
	defer f.Close()
	found := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		sep := slices.Index(fields, "-")
		if sep < 6 || sep+3 >= len(fields) {
			return errors.New("cannot read the list of mount points")
		}
		path := unescapeMount(fields[4])
		if path == mount {
			if found || fields[sep+1] != "bcachefs" {
				return fmt.Errorf("cannot verify the array mounted at %s", mount)
			}
			found = true
			if hasMountOption(fields[5], "ro") || hasMountOption(fields[sep+3], "ro") {
				return ErrReadOnly
			}
		} else if path == target || strings.HasPrefix(path, target+"/") || (strings.HasPrefix(path, mount+"/") && strings.HasPrefix(target, path+"/")) {
			return fmt.Errorf("unmount %s first", path)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("mount the array at %s first", mount)
	}
	return nil
}

// Read the app data setting directly. Status can tolerate missing
// metadata, but deletion must never silently use the default directory.
func (s *Service) checkProtectedSubvolume(ctx context.Context, pool bcachefs.Pool, path string) error {
	mp := pool.Mountdir
	if _, system := Rebase(path, mp+"/"+SnapshotsDir, ""); system {
		return errors.New("the snapshot directory is protected")
	}
	if s.meta == nil {
		return errors.New("cannot verify the app data directory")
	}
	raw, set, err := s.meta.Meta(ctx, appDataKey)
	if err != nil {
		return fmt.Errorf("read the app data directory: %w", err)
	}
	configured := ""
	if set {
		var rec appDataRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil || rec.PoolUUID == "" || !folderNameRE.MatchString(rec.Folder) {
			return errors.New("cannot verify the app data directory")
		}
		if rec.PoolUUID == pool.UUID {
			configured = mp + "/" + rec.Folder
		}
	}
	if s.isAppDataSubvolume(mp, path, configured) {
		return errors.New("the app data directory is protected")
	}
	return nil
}

// Status is cached and tolerates partial discovery. For deletion require a
// fresh match in both the status list and the tree including snapshots.
func (s *Service) deleteTarget(ctx context.Context, path string) (SubvolumeDeletePreview, error) {
	var out SubvolumeDeletePreview
	if !filepath.IsAbs(path) || path != filepath.Clean(path) || strings.TrimSpace(path) != path {
		return out, ErrUnknownSubvolume
	}
	pools, err := s.bc.DiscoverPools(ctx)
	if err != nil {
		return out, err
	}
	for _, pool := range pools {
		mp := pool.Mountdir
		sp, ok := s.cfg.Current().Pool(pool.UUID)
		if !ok || pool.State != "mounted" || mp == "" || mp != sp.MountedAt() || !strings.HasPrefix(path, mp+"/") {
			continue
		}
		if s.stackCheck == nil || s.backupCheck == nil {
			return out, errors.New("cannot check subvolume dependencies")
		}
		if err := s.checkProtectedSubvolume(ctx, pool, path); err != nil {
			return out, err
		}
		if err := s.checkSubvolumeMounts(mp, path); err != nil {
			return out, err
		}
		subs, err := s.bc.ListSubvolumes(ctx, mp)
		if err != nil {
			return out, err
		}
		idx := slices.IndexFunc(subs, func(v bcachefs.Subvolume) bool { return v.Path == path })
		if idx < 0 {
			return out, ErrUnknownSubvolume
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return out, err
		}
		if real != path {
			return out, ErrUnknownSubvolume
		}
		tree, err := s.bc.SubvolumeTree(ctx, mp)
		if err != nil {
			return out, err
		}
		for _, entry := range tree {
			if filepath.Join(mp, entry.Path) != path || entry.SnapshotParent != "" || entry.ID <= 1 || strconv.FormatUint(uint64(entry.ID), 10) != subs[idx].ID {
				continue
			}
			if len(entry.Children) > 0 {
				return out, fmt.Errorf("move or delete the nested subvolume %s first", filepath.Join(path, entry.Children[0].Path))
			}
			if err := s.stackCheck(ctx, path); err != nil {
				return out, err
			}
			if err := s.backupCheck(ctx, path); err != nil {
				return out, err
			}
			out.Identity = pool.UUID + "/" + subs[idx].ID
			out.Snapshots = entry.HasSnapshots(tree)
			return out, nil
		}
	}
	return out, fmt.Errorf("%w: select a user subvolume in Storage", ErrUnknownSubvolume)
}

func (s *Service) previewDelete(ctx context.Context, path string) (SubvolumeDeletePreview, error) {
	out, err := s.deleteTarget(ctx, path)
	if err != nil {
		return out, err
	}
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == path && !d.IsDir() {
			return ErrUnknownSubvolume
		}
		if p != path {
			out.NonEmpty = true
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("move or remove %s first. Only regular files and directories can be deleted", p)
		}
		out.Files++
		out.Bytes += info.Size()
		return nil
	})
	return out, err
}

func (s *Service) registerSubvolumeDelete(j *jobs.Service) {
	j.RegisterAction(JobActionSubvolumeDelete, jobs.ActionHandler{
		Feature:            "storage",
		RequiredScope:      httpx.ScopeOperator,
		ReconcilePolicy:    jobs.ReconcileInterrupt,
		AllowedPayloadKeys: []string{"delete_all_data", "identity"},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			path := rc.Job.Target.ID
			consent, _ := rc.Payload["delete_all_data"].(bool)
			identity, _ := rc.Payload["identity"].(string)
			if err := s.runSubvolumeDelete(ctx, path, identity, consent); err != nil {
				code := "subvolume_blocked"
				if errors.Is(err, ErrSubvolumeNotEmpty) {
					code = "subvolume_not_empty"
				}
				return jobs.RunResult{State: jobs.StateFailed, ErrorCode: code, Error: err.Error()}
			}
			return jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: "deleted"}
		},
	})
}

func (s *Service) runSubvolumeDelete(ctx context.Context, path, identity string, consent bool) error {
	// A walk may take minutes. Repeat the dependency and identity checks
	// afterwards under the same lock as array and app data changes.
	if consent {
		if _, err := s.previewDelete(ctx, path); err != nil {
			return err
		}
	}
	s.poolMu.Lock()
	defer s.poolMu.Unlock()
	current, err := s.deleteTarget(ctx, path)
	if err != nil {
		return err
	}
	if current.Identity != identity {
		return errors.New("the subvolume changed. Review it again in Storage")
	}
	if err := s.bc.DeleteSubvolume(ctx, path, consent); err != nil {
		return err
	}
	s.deletedSubvolume(ctx, path)
	return nil
}

// Keep the synchronous DELETE contract. A disconnected client can still
// inspect the outcome in Jobs.
func (s *Service) DeleteSubvolume(ctx context.Context, path, identity string, consent bool) error {
	j := s.jobsService()
	if j == nil {
		return errors.New("the job queue is unavailable")
	}
	target, err := s.deleteTarget(ctx, path)
	if err != nil {
		return deletionError(err)
	}
	if identity != "" && target.Identity != identity {
		return fmt.Errorf("%w: the subvolume changed. Review it again in Storage", ErrSubvolumeBlocked)
	}
	if err := bcachefs.CheckDeleteConsent(path, consent); err != nil {
		return err
	}
	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Action:    JobActionSubvolumeDelete,
		Target:    jobs.JobTarget{Kind: "subvolume", ID: path, Label: path},
		Links:     jobs.JobLinks{FeaturePath: "/storage"},
		DedupeKey: JobActionSubvolumeDelete + ":" + path,
		Payload:   map[string]any{"delete_all_data": consent, "identity": target.Identity},
	})
	if errors.Is(err, jobs.ErrDuplicateActive) {
		return fmt.Errorf("%w: deletion is already in progress. Check Jobs for the result", ErrSubvolumeBlocked)
	}
	if err != nil {
		return err
	}
	return waitSubvolumeDelete(ctx, j, job.ID)
}

func waitSubvolumeDelete(ctx context.Context, j *jobs.Service, id int64) error {
	cur, ch, cancel, err := j.SubscribeJob(ctx, id)
	if err != nil {
		return err
	}
	defer cancel()
	for !cur.State.IsTerminal() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-ch:
			if !ok {
				return fmt.Errorf("check job %d for the result", id)
			}
			cur = ev.Job
		}
	}
	if cur.State == jobs.StateCompleted {
		return nil
	}
	if cur.Error != nil {
		if cur.Error.Code == "subvolume_not_empty" {
			return ErrSubvolumeNotEmpty
		}
		return fmt.Errorf("%w: %s", ErrSubvolumeBlocked, cur.Error.Message)
	}
	return fmt.Errorf("%w: job %d %s", ErrSubvolumeBlocked, id, cur.State)
}

func deletionError(err error) error {
	if err == nil || errors.Is(err, ErrUnknownSubvolume) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrSubvolumeBlocked, err)
}

// ResolveExisting is p with the symlinks of its deepest existing ancestor
// resolved; the part that does not exist yet is kept as written.
func ResolveExisting(p string) (string, error) {
	rest := ""
	for cur := p; ; {
		_, err := os.Lstat(cur)
		if err == nil {
			real, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", fmt.Errorf("resolving %s: %w", cur, err)
			}
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolving %s: %w", cur, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}
