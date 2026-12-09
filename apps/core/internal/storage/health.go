package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/notifications"
)

// The storage problems: every array's state as a problem and a
// notification, raised and cleared in one place.
//
//	storage-missing:<array>   an auto-mount array is not mounted; bad when stacks wait on it, warn otherwise
//	storage-readonly:<array>  an array is mounted read-only; names the stacks it stopped
//	storage-degraded:<array>  mounted with a member missing
//	storage-errors:<array>    the filesystem's error counters rose
//	storage-io:<disk>         a member's I/O error counters rose
//	storage-full:<array>      at or over 90 % (warn) or 97 % (bad)
//
// <array> is the array's mount path without its leading slash (cache,
// pool2, or var/mnt/<name> for an array made before roles).
const problemScope = "storage-"

// problemsInterval is how often the problems are checked besides on every
// mount change. Each check computes the status and reads every mounted
// array's superblock once, as the SMART readings do: the same pace, so a
// disk is not read more often than it already was.
const problemsInterval = healthInterval

const (
	fullWarnPercent = 90
	fullBadPercent  = 97
)

// counterHold is how long a rise in an error counter keeps its problem
// open: a counter does not go down, so the problem clears once it has not
// risen for this long.
const counterHold = 24 * time.Hour

// countersKey is the meta row that keeps the error counters across
// restarts, so a rise while the daemon was down is still seen.
const countersKey = "storage.error_counters"

// ProblemSink is the notifier as the storage problems use it
// (*notifications.Notifier).
type ProblemSink interface {
	Reconcile(ctx context.Context, scope string, current []notifications.Problem) (notifications.Result, error)
}

// UseProblems lets storage raise and clear its problems.
func (s *Service) UseProblems(p ProblemSink) { s.problems = p }

// errorCounter is one error counter as last read: a filesystem's
// ("fs:<uuid>") or a member's ("dev:<uuid>:<dev-N>").
type errorCounter struct {
	Total     uint64    `json:"total"`
	RoseAt    time.Time `json:"rose_at,omitzero"`
	Rise      uint64    `json:"rise,omitempty"` // how much it rose when it last did
	Pool      string    `json:"pool"`           // the array's uuid
	MountPath string    `json:"mount_path"`
	Label     string    `json:"label"`
	Disk      string    `json:"disk,omitempty"` // a member's block device, such as sda
}

func arrayKey(prefix, mountPath string) string {
	return prefix + strings.TrimPrefix(mountPath, "/")
}

// CheckProblems reads every recorded array's state and sets the storage
// problems to match. It runs on a timer and after every mount change.
func (s *Service) CheckProblems(ctx context.Context) {
	if s.problems == nil {
		return
	}
	s.problemMu.Lock()
	defer s.problemMu.Unlock()
	st, err := s.Status(ctx)
	if err != nil {
		// Without a reading, open problems stay as they are.
		s.log.Warn("storage problems not checked", "error", err)
		return
	}
	current := s.problemsFor(ctx, st)
	if _, err := s.problems.Reconcile(ctx, problemScope, current); err != nil {
		s.log.Warn("storage problems not delivered", "error", err)
	}
}

func (s *Service) problemsFor(ctx context.Context, st StorageStatus) []notifications.Problem {
	pools := map[string]Pool{}
	for _, p := range st.Pools {
		pools[p.Uuid] = p
	}
	s.loadCounters(ctx)
	var out []notifications.Problem
	recorded := map[string]bool{}
	for _, sp := range s.cfg.Current().Pools {
		recorded[sp.UUID] = true
		label, mp := arrayLabel(sp), sp.MountedAt()
		fields := func(more ...string) notifications.Fields {
			f := notifications.Fields{"array": label, "mount_path": mp}
			for i := 0; i+1 < len(more); i += 2 {
				f[more[i]] = more[i+1]
			}
			return f
		}
		p, found := pools[sp.UUID]
		if !found || p.State != Mounted {
			if !sp.AutoMount {
				continue // the operator unmounted it
			}
			stacks := s.stacksOn(ctx, mp)
			level, detail := "warn", fmt.Sprintf("%s (%s) is not mounted.", label, mp)
			if len(stacks) > 0 {
				level = "bad"
				detail = fmt.Sprintf("%s (%s) is not mounted. Waiting stacks: %s.", label, mp, strings.Join(stacks, ", "))
			}
			out = append(out, notifications.Problem{
				Key: arrayKey("storage-missing:", mp), Title: label + " did not mount", Detail: detail,
				Path: "/storage", Event: "storage.missing", Code: notifications.CodeStorageMissing,
				Fields: fields("stacks", strings.Join(stacks, ","), "level", level),
			})
			continue
		}
		if p.ReadOnly {
			stacks := s.stacksOn(ctx, mp)
			detail := fmt.Sprintf("%s (%s) is mounted read-only.", label, mp)
			if len(stacks) > 0 {
				detail = fmt.Sprintf("%s (%s) is mounted read-only. Stopped stacks: %s.", label, mp, strings.Join(stacks, ", "))
			}
			out = append(out, notifications.Problem{
				Key: arrayKey("storage-readonly:", mp), Title: label + " is read-only", Detail: detail,
				Path: "/storage", Event: "storage.readonly", Code: notifications.CodeStorageReadOnly,
				Fields: fields("stacks", strings.Join(stacks, ",")),
			})
		}
		if len(p.Missing) > 0 {
			out = append(out, notifications.Problem{
				Key: arrayKey("storage-degraded:", mp), Title: label + " is degraded",
				Detail: fmt.Sprintf("%s (%s) is mounted without %s.", label, mp, strings.Join(p.Missing, ", ")),
				Path:   "/storage", Event: "storage.degraded", Code: notifications.CodeStorageDegraded,
				Fields: fields("disks", strings.Join(p.Missing, ",")),
			})
		}
		if p.Usage != nil && p.Usage.UsedPercent >= fullWarnPercent {
			level := "warn"
			if p.Usage.UsedPercent >= fullBadPercent {
				level = "bad"
			}
			pct := strconv.Itoa(int(p.Usage.UsedPercent))
			out = append(out, notifications.Problem{
				Key: arrayKey("storage-full:", mp), Title: label + " is " + pct + "% full",
				Detail: fmt.Sprintf("%s (%s) has %s free.", label, mp, fmtSize(p.Usage.AvailableBytes)),
				Path:   "/storage", Event: "storage.full", Code: notifications.CodeStorageFull,
				Fields: fields("percent", pct, "level", level),
			})
		}
		s.readCounters(ctx, sp, p)
	}
	for k, c := range s.counters {
		if !recorded[c.Pool] {
			delete(s.counters, k)
		}
	}
	s.saveCounters(ctx)
	return append(out, s.counterProblems()...)
}

// stacksOn names the stacks whose state is on the array at mountPath, sorted.
func (s *Service) stacksOn(ctx context.Context, mountPath string) []string {
	if s.mountListener == nil {
		return nil
	}
	out := s.mountListener.StacksOn(ctx, mountPath)
	slices.Sort(out)
	return out
}

// readCounters reads a mounted array's error counters and notes a rise.
// The first reading of a counter is its baseline.
func (s *Service) readCounters(ctx context.Context, sp config.Pool, p Pool) {
	note := func(key string, total uint64, disk string) {
		c, seen := s.counters[key]
		if seen && total > c.Total {
			c.RoseAt, c.Rise = s.now(), total-c.Total
		}
		c.Total, c.Pool, c.MountPath, c.Label = total, sp.UUID, sp.MountedAt(), arrayLabel(sp)
		if disk != "" {
			c.Disk = disk
		}
		s.counters[key] = c
	}
	for _, d := range p.Disks {
		if d.Path == "" {
			continue
		}
		n, err := s.bc.FSErrors(ctx, d.Path)
		if err != nil {
			s.log.Debug("filesystem error counters not read", "array", arrayLabel(sp), "device", d.Path, "error", err)
			continue
		}
		note("fs:"+sp.UUID, n, "")
		break // every member holds the same superblock
	}
	members, err := s.bc.IOErrors(sp.UUID)
	if err != nil {
		s.log.Debug("member I/O error counters not read", "array", arrayLabel(sp), "error", err)
		return
	}
	for _, m := range members {
		disk := m.Name
		if disk == "" {
			disk = m.Label
		}
		note("dev:"+sp.UUID+":"+m.Dev, m.Total, disk)
	}
}

// counterProblems are the problems of the counters that rose within the hold.
func (s *Service) counterProblems() []notifications.Problem {
	var out []notifications.Problem
	keys := make([]string, 0, len(s.counters))
	for k := range s.counters {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		c := s.counters[k]
		if c.RoseAt.IsZero() || s.now().Sub(c.RoseAt) >= counterHold {
			continue
		}
		rise, total := strconv.FormatUint(c.Rise, 10), strconv.FormatUint(c.Total, 10)
		f := notifications.Fields{"array": c.Label, "mount_path": c.MountPath, "count": rise, "total": total}
		if strings.HasPrefix(k, "fs:") {
			out = append(out, notifications.Problem{
				Key: arrayKey("storage-errors:", c.MountPath), Title: c.Label + " found filesystem errors",
				Detail: fmt.Sprintf("The error counters of %s (%s) rose by %s, to %s.", c.Label, c.MountPath, rise, total),
				Path:   "/storage", Event: "storage.errors", Code: notifications.CodeStorageErrors, Fields: f,
			})
			continue
		}
		f["disk"] = c.Disk
		out = append(out, notifications.Problem{
			Key: "storage-io:" + c.Disk, Title: "Disk " + c.Disk + " has I/O errors",
			Detail: fmt.Sprintf("The I/O error counters of %s in %s rose by %s, to %s.", c.Disk, c.Label, rise, total),
			Path:   "/storage", Event: "storage.io", Code: notifications.CodeStorageIO, Fields: f,
		})
	}
	return out
}

func (s *Service) loadCounters(ctx context.Context) {
	if s.countersReady {
		return
	}
	s.countersReady = true
	s.counters = map[string]errorCounter{}
	if s.meta == nil {
		return
	}
	v, ok, err := s.meta.Meta(ctx, countersKey)
	if err != nil || !ok {
		return
	}
	if err := json.Unmarshal([]byte(v), &s.counters); err != nil {
		s.log.Warn("stored error counters unreadable; they start over", "error", err)
		s.counters = map[string]errorCounter{}
		return
	}
	s.countersSaved = v
}

func (s *Service) saveCounters(ctx context.Context) {
	if s.meta == nil {
		return
	}
	b, err := json.Marshal(s.counters)
	if err != nil || string(b) == s.countersSaved {
		return
	}
	s.countersSaved = string(b)
	if err := s.meta.SetMeta(ctx, countersKey, string(b)); err != nil {
		s.log.Warn("error counters not stored", "error", err)
	}
}

// fmtSize is bytes in binary units with one decimal, such as 1.5 TiB.
func fmtSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
