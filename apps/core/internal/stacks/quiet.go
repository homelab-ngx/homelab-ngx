package stacks

import (
	"context"
	"slices"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/store"
)

// Quiet updates: a running stack's dependency-only update (update_reasons
// is just dependencies, appversions.go) is applied without asking, at
// night, at most once a week per stack and one stack at a time, when the
// host's setting or the stack's own choice says so. It is the operator's
// Update, health check and rollback included; only its success is not
// notified. Off by default. An app version change, a definition, new grants,
// missing values, a frozen or a stopped stack always wait for the operator.

// metaQuietUpdates holds the host's setting (StackSettings.QuietUpdates).
const metaQuietUpdates = "stacks_quiet_updates"

// Values of the host's setting.
const (
	quietSettingOff          = "off"
	quietSettingDependencies = "dependencies"
)

const (
	// quietEvery is how often the night window is looked for.
	quietEvery = 15 * time.Minute
	// quietGap is the least time between two quiet updates of a stack.
	quietGap = 7 * 24 * time.Hour
	// The night window, in the host's time zone: from quietFrom:00 to
	// quietTo:00.
	quietFrom, quietTo = 2, 5
)

// Settings is the host's settings for every stack.
func (s *Service) Settings(ctx context.Context) (StackSettings, error) {
	v, _, err := s.st.Meta(ctx, metaQuietUpdates)
	if err != nil {
		return StackSettings{}, err
	}
	if v != quietSettingDependencies {
		v = quietSettingOff
	}
	return StackSettings{QuietUpdates: v}, nil
}

// SetSettings changes the host's settings for every stack.
func (s *Service) SetSettings(ctx context.Context, in StackSettings) (StackSettings, error) {
	switch in.QuietUpdates {
	case quietSettingOff, quietSettingDependencies:
	default:
		return StackSettings{}, httpx.BadRequest("invalid_quiet_updates", "quiet_updates is off or dependencies, not %q", in.QuietUpdates)
	}
	if err := s.st.SetMeta(ctx, metaQuietUpdates, in.QuietUpdates); err != nil {
		return StackSettings{}, err
	}
	s.log.Info("stack quiet updates set", "quiet_updates", in.QuietUpdates)
	return s.Settings(ctx)
}

// SetQuietUpdates sets whether the stack's dependency-only updates are
// applied without asking: on, off, or default for the host's setting.
func (s *Service) SetQuietUpdates(ctx context.Context, name string, v StackQuietUpdates) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	stored, ok := quietStored(v)
	if !ok {
		return Stack{}, httpx.BadRequest("invalid_quiet_updates", "quiet_updates is default, on or off, not %q", v)
	}
	if err := s.st.Queries().SetStackQuietUpdates(ctx, store.SetStackQuietUpdatesParams{Name: name, QuietUpdates: stored}); err != nil {
		return Stack{}, err
	}
	s.writeLock(ctx)
	return s.Get(ctx, name)
}

// quietStored is how v is stored: "" for default.
func quietStored(v StackQuietUpdates) (string, bool) {
	switch v {
	case QuietDefault, "":
		return "", true
	case QuietOn, QuietOff:
		return string(v), true
	}
	return "", false
}

func quietView(stored string) StackQuietUpdates {
	switch stored {
	case "on":
		return QuietOn
	case "off":
		return QuietOff
	}
	return QuietDefault
}

// quietWanted reports whether r's dependency-only updates are applied
// without asking under the host's setting.
func quietWanted(r store.Stack, setting string) bool {
	switch r.QuietUpdates {
	case "on":
		return true
	case "off":
		return false
	}
	return setting == quietSettingDependencies
}

// RunQuietUpdates applies dependency-only updates in the night window until
// ctx ends.
func (s *Service) RunQuietUpdates(ctx context.Context) {
	t := time.NewTicker(quietEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if s.inNight() {
				s.quietOnce(ctx)
			}
		}
	}
}

// inNight reports whether it is night in the host's time zone.
func (s *Service) inNight() bool {
	loc, err := time.LoadLocation(s.timeZone())
	if err != nil {
		loc = time.Local
	}
	h := s.now().In(loc).Hour()
	return h >= quietFrom && h < quietTo
}

// quietOnce updates, one after another, each stack quietDue finds. Each is
// looked at again just before it starts: the update before it may have
// taken a while, and the night may be over.
func (s *Service) quietOnce(ctx context.Context) []string {
	var done []string
	for _, name := range s.quietDue(ctx) {
		if ctx.Err() != nil || !s.inNight() {
			break
		}
		r, err := s.row(ctx, name)
		if err != nil {
			continue
		}
		set, err := s.Settings(ctx)
		if err != nil || !s.quietEligible(ctx, r, set.QuietUpdates) {
			continue
		}
		if err := s.st.Queries().SetStackQuietAppliedAt(ctx, store.SetStackQuietAppliedAtParams{Name: name, At: s.now().UnixMilli()}); err != nil {
			s.log.Warn("stack quiet update not recorded", "stack", name, "error", err)
			continue
		}
		s.event(name, journal.Info, "applying a dependency-only update without asking")
		s.quietUpdate(ctx, name)
		done = append(done, name)
	}
	return done
}

// quietDue are the stacks a quiet update would update now, by name.
func (s *Service) quietDue(ctx context.Context) []string {
	set, err := s.Settings(ctx)
	if err != nil {
		s.log.Warn("stack settings not read", "error", err)
		return nil
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil
	}
	var due []string
	for _, r := range rows {
		if s.quietEligible(ctx, r, set.QuietUpdates) {
			due = append(due, r.Name)
		}
	}
	return due
}

// quietEligible reports whether r's waiting update may be applied without
// asking now: the setting wants it, its last one was a week ago or more, it
// runs, is not frozen, waits on no approval or value, and its only waiting
// change is dependencies.
func (s *Service) quietEligible(ctx context.Context, r store.Stack, setting string) bool {
	if !quietWanted(r, setting) || r.ApprovedRev == "" || r.Generation == 0 || r.OpKind != "" {
		return false
	}
	if r.FetchedRev != r.ApprovedRev {
		return false
	}
	if r.QuietAppliedAt != 0 && s.now().Sub(time.UnixMilli(r.QuietAppliedAt)) < quietGap {
		return false
	}
	g, err := s.generation(ctx, r)
	if err != nil || g == nil {
		return false
	}
	if !slices.Equal(pendingReasons(r, *g, false), []StackUpdateReason{UpdateReasonDependencies}) {
		return false
	}
	// The base of the commit is built first: the update is quick then.
	if s.nixStore.BaseWaiting(r.NixpkgsRev) {
		return false
	}
	if s.variablesGate(r) != nil || s.disabledGate(r) != nil || !s.isRunning(ctx, r.Name) || s.frozen(ctx, r.Name) {
		return false
	}
	return true
}

// quietLocked is a lock's quiet_updates as stored; anything but on or off
// follows the host's setting.
func quietLocked(v string) string {
	if v == "on" || v == "off" {
		return v
	}
	return ""
}
