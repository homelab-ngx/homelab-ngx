package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// settingsKey is the meta row that keeps the storage settings.
const settingsKey = "storage.settings"

// The limits the settings take, in hours.
const (
	maxCheckEveryHours = 24
	maxErrorHoldHours  = 720
)

var (
	// ErrCheckEvery is a check interval outside 1 to 24 hours.
	ErrCheckEvery = errors.New("check_every_hours must be 1 to 24")
	// ErrErrorHold is an error hold outside 1 to 720 hours.
	ErrErrorHold = errors.New("error_hold_hours must be 1 to 720")
)

// StorageSettings are how the daemon watches the arrays.
type StorageSettings struct {
	// CheckEveryHours How often the arrays' health is checked: fill, missing members and error counters. Every check reads a superblock from each mounted array. A mount change is checked at once.
	CheckEveryHours int `json:"check_every_hours" minimum:"1" maximum:"24" doc:"How often the arrays' health is checked: fill, missing members and error counters. Every check reads a superblock from each mounted array. A mount change is checked at once."`
	// ErrorHoldHours How long an error problem stays open after its counter last rose. Error counters never go down.
	ErrorHoldHours int `json:"error_hold_hours" minimum:"1" maximum:"720" doc:"How long an error problem stays open after its counter last rose. Error counters never go down."`
}

// DefaultSettings is what a host that never saved the settings uses.
func DefaultSettings() StorageSettings {
	return StorageSettings{CheckEveryHours: 6, ErrorHoldHours: 24}
}

func (v StorageSettings) valid() error {
	if v.CheckEveryHours < 1 || v.CheckEveryHours > maxCheckEveryHours {
		return ErrCheckEvery
	}
	if v.ErrorHoldHours < 1 || v.ErrorHoldHours > maxErrorHoldHours {
		return ErrErrorHold
	}
	return nil
}

// Settings returns the saved settings, or the defaults. A stored value out
// of range takes its default.
func (s *Service) Settings(ctx context.Context) StorageSettings {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.settings != nil {
		return *s.settings
	}
	out := DefaultSettings()
	if s.meta != nil {
		if v, ok, err := s.meta.Meta(ctx, settingsKey); err != nil {
			s.log.Warn("storage settings unreadable; using the defaults", "error", err)
			return out
		} else if ok {
			var stored StorageSettings
			if err := json.Unmarshal([]byte(v), &stored); err != nil {
				s.log.Warn("storage settings unreadable; using the defaults", "error", err)
			} else {
				if stored.CheckEveryHours >= 1 && stored.CheckEveryHours <= maxCheckEveryHours {
					out.CheckEveryHours = stored.CheckEveryHours
				}
				if stored.ErrorHoldHours >= 1 && stored.ErrorHoldHours <= maxErrorHoldHours {
					out.ErrorHoldHours = stored.ErrorHoldHours
				}
			}
		}
	}
	s.settings = &out
	return out
}

// SetSettings saves the settings. They apply at once: the check loop takes
// the new interval, and the problems are checked again with the new hold.
func (s *Service) SetSettings(ctx context.Context, in StorageSettings) (StorageSettings, error) {
	if err := in.valid(); err != nil {
		return StorageSettings{}, err
	}
	if s.meta != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return StorageSettings{}, err
		}
		if err := s.meta.SetMeta(ctx, settingsKey, string(b)); err != nil {
			return StorageSettings{}, err
		}
	}
	s.settingsMu.Lock()
	s.settings = &in
	s.settingsMu.Unlock()
	select {
	case s.settingsChanged <- struct{}{}:
	default: // a wake is already pending
	}
	return in, nil
}

// checkEvery is the interval between health checks.
func (s *Service) checkEvery(ctx context.Context) time.Duration {
	return time.Duration(s.Settings(ctx).CheckEveryHours) * time.Hour
}

// errorHold is how long a rise in an error counter keeps its problem open.
func (s *Service) errorHold(ctx context.Context) time.Duration {
	return time.Duration(s.Settings(ctx).ErrorHoldHours) * time.Hour
}

// runProblems checks the problems now and then every checkEvery, taking a
// changed setting at once.
func (s *Service) runProblems(ctx context.Context) {
	for {
		s.CheckProblems(ctx)
		t := time.NewTimer(s.checkEvery(ctx))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.settingsChanged:
			t.Stop()
		}
	}
}
