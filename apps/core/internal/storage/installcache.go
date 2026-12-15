package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// An install that split the system disk leaves the rest of it as an
// unformatted partition (systemd-repart cannot make bcachefs). At the first
// start the daemon makes it a Cache labelled "Cache" at /cache and sets the
// app-data folder there, before it starts any stack. A failure leaves app
// data on /var; the stacks then raise appdata-on-system with its error.

// installCacheKey is the meta row that remembers the step: written as
// pending when the daemon reads install.json (which the host settings then
// remove), so a restart before the Cache is made still makes it.
const installCacheKey = "storage.install_cache"

// InstallCacheLabel is the label the first start gives the install's Cache.
const InstallCacheLabel = "Cache"

const (
	installCachePending = "pending"
	installCacheRunning = "running"
	installCacheDone    = "done"
	installCacheFailed  = "failed"
)

type installCacheRecord struct {
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// NoteInstallSplit records that the install split the system disk, so the
// Cache is made at this start (MakeInstallCache). Only the first word
// counts: a host that has made or failed its Cache is left alone.
func (s *Service) NoteInstallSplit(ctx context.Context, split bool) {
	if !split || s.meta == nil {
		return
	}
	if _, ok, err := s.meta.Meta(ctx, installCacheKey); err != nil || ok {
		return
	}
	if err := s.saveInstallCache(ctx, installCacheRecord{State: installCachePending}); err != nil {
		s.log.Error("the install's Cache is not remembered", "error", err)
	}
}

// MakeInstallCache makes the Cache an install that split the system disk
// left a partition for: the partition of GPT type typ and name label on
// the system disk, unformatted and not mounted. It does nothing unless
// NoteInstallSplit left the step pending.
func (s *Service) MakeInstallCache(ctx context.Context, typ, label string) {
	if s.meta == nil {
		return
	}
	raw, ok, err := s.meta.Meta(ctx, installCacheKey)
	if err != nil || !ok {
		return
	}
	var rec installCacheRecord
	if json.Unmarshal([]byte(raw), &rec) != nil || rec.State != installCachePending {
		s.setInstallCache(rec)
		return
	}
	s.setInstallCache(installCacheRecord{State: installCacheRunning})
	s.log.Info("making the install's Cache for app data")
	rec = installCacheRecord{State: installCacheDone}
	if err := s.makeInstallCache(ctx, typ, label); err != nil {
		s.log.Error("the install's Cache was not made; app data stays on /var", "error", err)
		rec = installCacheRecord{State: installCacheFailed, Error: err.Error()}
	}
	if err := s.saveInstallCache(ctx, rec); err != nil {
		s.log.Error("the install's Cache step is not stored", "error", err)
	}
}

func (s *Service) makeInstallCache(ctx context.Context, typ, label string) error {
	if s.AppDataPath() != "" {
		return errors.New("the app-data directory is already set")
	}
	part, ok, err := s.findSystemPart(ctx, typ, label)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("no partition %s on the system disk", label)
	case part.Mounted:
		return fmt.Errorf("%s is mounted", part.Path)
	case part.FSType != "":
		// Never erased here: the operator decides (Storage page).
		return fmt.Errorf("%s already holds %s", part.Path, part.FSType)
	}
	p, err := s.CreatePool(ctx, PoolCreateRequest{Role: RoleCache, Label: InstallCacheLabel, Disks: []string{part.Path}})
	if err != nil {
		return fmt.Errorf("making the Cache on %s: %w", part.Path, err)
	}
	if _, err := s.SetAppData(ctx, AppDataSetRequest{PoolUUID: p.Uuid, Folder: AppdataDir}); err != nil {
		return fmt.Errorf("setting the app-data directory: %w", err)
	}
	return nil
}

func (s *Service) saveInstallCache(ctx context.Context, rec installCacheRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	s.setInstallCache(rec)
	return s.meta.SetMeta(ctx, installCacheKey, string(b))
}

func (s *Service) setInstallCache(rec installCacheRecord) {
	s.dataMu.Lock()
	s.installCache = rec
	s.dataMu.Unlock()
	s.invalidate()
}

// installCacheState is the step as the status shows it: running, or failed
// with its error while the app-data folder is still unset; else empty.
func (s *Service) installCacheState() (state, errText string) {
	s.dataMu.Lock()
	rec := s.installCache
	s.dataMu.Unlock()
	switch rec.State {
	case installCachePending, installCacheRunning:
		return installCacheRunning, ""
	case installCacheFailed:
		if s.AppDataPath() == "" {
			return installCacheFailed, rec.Error
		}
	}
	return "", ""
}
