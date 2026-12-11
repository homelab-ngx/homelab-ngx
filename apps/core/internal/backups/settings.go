package backups

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/internal/store"
)

// settingsSection is the host_settings row the backup settings live in.
const settingsSection = "backups"

// Priority is how hard a backup's unit competes with the stacks for CPU and
// disk.
type Priority string

const (
	// PriorityLow yields to the stacks: the CPU and disk go to them first.
	PriorityLow Priority = "low"
	// PriorityNormal shares the CPU and disk evenly with the stacks.
	PriorityNormal Priority = "normal"
)

// Schema documents Priority as its enum.
func (Priority) Schema(huma.Registry) *huma.Schema {
	return enumSchema(PriorityLow, PriorityNormal)
}

// Slice is the slice every run and preview unit starts in. It sits at the
// root beside machine.slice, which holds the stacks, so its weights set how
// the backups share the CPU and the disk with the stacks. A slice in
// system.slice would only be weighed against the host's other services.
// (A dash in the name would nest it: homelab-backup.slice is in
// homelab.slice.)
const Slice = "backup.slice"

// properties are the unit properties a priority sets. They order the unit's
// processes inside the slice; sliceProperties set the slice against the
// stacks.
func (p Priority) properties() []string {
	if p == PriorityNormal {
		return []string{"Nice=0", "IOSchedulingClass=best-effort", "IOSchedulingPriority=4"}
	}
	return []string{"Nice=10", "IOSchedulingClass=idle"}
}

// sliceProperties are the weights a priority gives the backup slice.
// machine.slice keeps systemd's default of 100: Low gets a fifth of the
// stacks' share when both want the CPU or the disk, Normal the same share.
// IOWeight takes effect only where the disk's scheduler weighs cgroups
// (BFQ, or io.cost).
func (p Priority) sliceProperties() []string {
	if p == PriorityNormal {
		return []string{"CPUWeight=100", "IOWeight=100"}
	}
	return []string{"CPUWeight=20", "IOWeight=20"}
}

// maxTimeLimitHours caps the time limit at 30 days.
const maxTimeLimitHours = 720

// BackupSettings are the settings every backup shares.
type BackupSettings struct {
	// Priority How hard a run or preview competes with the stacks for CPU and disk. Runs and previews share backup.slice beside the stacks' machine.slice. low: the slice weighs a fifth of the stacks, and a run has Nice 10 and idle I/O. normal: the slice weighs the same as the stacks. Applies from the next run or preview.
	Priority Priority `json:"priority" doc:"How hard a run or preview competes with the stacks for CPU and disk. Runs and previews share backup.slice beside the stacks' machine.slice. low: the slice weighs a fifth of the stacks, and a run has Nice 10 and idle I/O. normal: the slice weighs the same as the stacks. Applies from the next run or preview."`
	// WarnUncovered Warn about recommended stack folders that no backup includes: the notification when a stack recommends a new one, and the warning on the dashboard.
	WarnUncovered bool `json:"warn_uncovered" doc:"Warn about recommended stack folders that no backup includes: the notification when a stack recommends a new one, and the warning on the dashboard."`
	// TimeLimitHours A run still going after this many hours is stopped; 0 for no limit. Applies from the next run.
	TimeLimitHours int `json:"time_limit_hours" minimum:"0" maximum:"720" doc:"A run still going after this many hours is stopped; 0 for no limit. Applies from the next run."`
}

// DefaultSettings is what a host that never saved the settings uses.
func DefaultSettings() BackupSettings {
	return BackupSettings{Priority: PriorityLow, WarnUncovered: true, TimeLimitHours: 72}
}

// Settings returns the saved settings, or the defaults.
func (s *Service) Settings(ctx context.Context) (BackupSettings, error) {
	rows, err := s.q.ListHostSettings(ctx)
	if err != nil {
		return BackupSettings{}, err
	}
	out := DefaultSettings()
	for _, r := range rows {
		if r.Section != settingsSection {
			continue
		}
		if err := json.Unmarshal([]byte(r.Value), &out); err != nil {
			return BackupSettings{}, fmt.Errorf("read backup settings: %w", err)
		}
	}
	if out.Priority != PriorityNormal {
		out.Priority = PriorityLow
	}
	if out.TimeLimitHours < 0 || out.TimeLimitHours > maxTimeLimitHours {
		out.TimeLimitHours = DefaultSettings().TimeLimitHours
	}
	return out, nil
}

// settingsOrDefault is Settings for a caller that must go on: it logs a
// read error and uses the defaults.
func (s *Service) settingsOrDefault(ctx context.Context) BackupSettings {
	v, err := s.Settings(ctx)
	if err != nil {
		s.log.Warn("read backup settings; using the defaults", "error", err)
		return DefaultSettings()
	}
	return v
}

// SetSettings saves the settings.
func (s *Service) SetSettings(ctx context.Context, in BackupSettings) (BackupSettings, error) {
	if err := checkSettings(in); err != nil {
		return BackupSettings{}, err
	}
	v, err := json.Marshal(in)
	if err != nil {
		return BackupSettings{}, err
	}
	if err := s.q.UpsertHostSetting(ctx, store.UpsertHostSettingParams{
		Section: settingsSection, Value: string(v), UpdatedAt: s.now().UnixMilli(),
	}); err != nil {
		return BackupSettings{}, err
	}
	return in, nil
}

func checkSettings(in BackupSettings) error {
	if in.Priority != PriorityLow && in.Priority != PriorityNormal {
		return invalid("invalid_priority", "priority must be low or normal")
	}
	if in.TimeLimitHours < 0 || in.TimeLimitHours > maxTimeLimitHours {
		return invalid("invalid_time_limit", "time_limit_hours must be 0 to %d", maxTimeLimitHours)
	}
	return nil
}

// unitProperties are the systemd-run properties the settings set on a run's
// or preview's unit.
func (v BackupSettings) unitProperties() []string {
	limit := "RuntimeMaxSec=infinity"
	if v.TimeLimitHours > 0 {
		limit = fmt.Sprintf("RuntimeMaxSec=%dh", v.TimeLimitHours)
	}
	return append(v.Priority.properties(), limit)
}
