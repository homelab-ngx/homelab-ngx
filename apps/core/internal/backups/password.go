package backups

import (
	"context"
	"fmt"
	"strings"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/store"
)

// keyUser labels the keys the daemon adds in `restic key list`.
const keyUser = "homelab-ngx"

// ChangePassword gives a restic destination a new password. It adds a restic
// key for the new password (`restic key add`): the repository's data is not
// rewritten and the old key stays, so an old recovery kit, and a stopped
// server that shares the repository, still open it. The daemon then stores
// the new password and returns the new recovery kit. The recovery kit stays
// confirmed: the old kit still works, so runs need not wait for the new one.
//
// It is refused while a backup, a repository check or a restore uses the
// destination, and holds the destination's lock while it runs.
func (s *Service) ChangePassword(ctx context.Context, id int64, in PasswordChangeRequest) (DestinationPasswordChanged, error) {
	row, err := s.destination(ctx, id)
	if err != nil {
		return DestinationPasswordChanged{}, err
	}
	if row.Kind != string(KindRestic) {
		return DestinationPasswordChanged{}, invalid("invalid_destination", "only a restic destination has a password")
	}
	if strings.TrimSpace(in.Confirm) != row.Name {
		return DestinationPasswordChanged{}, ErrConfirm
	}
	newPW, generated := in.Password, ""
	if newPW == "" {
		if generated, err = newPassword(); err != nil {
			return DestinationPasswordChanged{}, err
		}
		newPW = generated
	} else if err := checkNewPassword(newPW); err != nil {
		return DestinationPasswordChanged{}, err
	}

	unlock, err := s.claimDestination(ctx, row)
	if err != nil {
		return DestinationPasswordChanged{}, err
	}
	defer unlock()

	// Re-read under the lock: the settings may have changed meanwhile.
	row, err = s.destination(ctx, id)
	if err != nil {
		return DestinationPasswordChanged{}, err
	}
	cfg := parseDestConfig(row)
	if cfg.Restic == nil {
		return DestinationPasswordChanged{}, invalid("invalid_destination", "destination %q has no restic settings", row.Name)
	}
	sec, err := s.open(row)
	if err != nil {
		return DestinationPasswordChanged{}, err
	}
	if newPW == sec.Password {
		return DestinationPasswordChanged{}, invalid("same_password", "that is the destination's password now")
	}

	res, err := s.runProbe(ctx, row.Name, cfg.Restic.Repository, sec.Password, sec.Env, runfile.ProbeSpec{
		Mode: runfile.ProbeAddKey, NewPassword: newPW, KeyHost: s.cfg.ServerID, KeyUser: keyUser,
	})
	if err != nil {
		return DestinationPasswordChanged{}, err
	}
	if !res.Ok {
		if res.keyID != "" {
			s.log.Warn("restic key added but not used", "destination", row.Name, "key", res.keyID, "error", res.Detail)
		}
		return DestinationPasswordChanged{}, probeError(res)
	}

	sec.Password = newPW
	sealed, err := s.seal(sec)
	if err != nil {
		return DestinationPasswordChanged{}, fmt.Errorf("encrypt the destination's secrets: %w", err)
	}
	if err := s.q.UpdateBackupDestination(ctx, store.UpdateBackupDestinationParams{
		Name: row.Name, Config: row.Config, DeleteRemoved: row.DeleteRemoved,
		KeepDaily: row.KeepDaily, KeepWeekly: row.KeepWeekly, KeepMonthly: row.KeepMonthly, KeepYearly: row.KeepYearly,
		Secret: sealed, UpdatedAt: s.now().UnixMilli(), ID: id,
	}); err != nil {
		// The key is in the repository but the daemon still uses the old
		// password, which keeps working.
		s.log.Warn("restic key added but not stored", "destination", row.Name, "key", res.keyID, "error", err)
		return DestinationPasswordChanged{}, err
	}
	s.log.Info("restic repository password changed", "destination", row.Name, "key", res.keyID)

	d, err := s.destinationByID(ctx, id)
	if err != nil {
		return DestinationPasswordChanged{}, err
	}
	return DestinationPasswordChanged{
		Destination:       d,
		GeneratedPassword: generated,
		RecoveryKit:       FormatRecoveryKit(row.Name, cfg.Restic.Repository, newPW, sec.Env),
		KeyId:             res.keyID,
	}, nil
}

// claimDestination takes a destination's lock without waiting, for work that
// must not overlap a job on it. It fails with ErrDestinationBusy, naming the
// job, while a backup copies to it, a repository check runs on it, a restore
// reads from it, or anything else holds its lock.
func (s *Service) claimDestination(ctx context.Context, row store.BackupDestination) (func(), error) {
	targets, err := s.q.ListBackupTargets(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	job := ""
	for _, t := range targets {
		if t.DestinationID != row.ID {
			continue
		}
		if _, ok := s.running[t.BackupID]; ok {
			job = "a backup copies to it"
			break
		}
	}
	if job == "" && s.checking[row.ID] {
		job = "a repository check runs on it"
	}
	if job == "" && s.activeRestore != 0 {
		if op := s.restores[s.activeRestore]; op != nil && op.view.DestinationId == row.ID {
			job = "a restore reads from it"
		}
	}
	if job == "" {
		for _, r := range s.installedRestores {
			if r.job.DestinationId == row.ID && r.job.Status == InstalledRestoreRunning {
				job = "a restore reads from it"
				break
			}
		}
	}
	s.mu.Unlock()
	if job != "" {
		return nil, fmt.Errorf("%w: %s; try again when it ends", ErrDestinationBusy, job)
	}
	ch := s.destLockChan(row.ID)
	select {
	case ch <- struct{}{}:
	default:
		return nil, fmt.Errorf("%w: another job holds it; try again when it ends", ErrDestinationBusy)
	}
	released := false
	return func() {
		if !released {
			released = true
			<-ch
		}
	}, nil
}
