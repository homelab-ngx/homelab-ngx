package stacks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// The update check reads every stack's source this often, starting a little
// after the daemon starts so a boot is not slowed by it.
const (
	checkEvery      = 6 * time.Hour
	firstCheckAfter = 10 * time.Minute
)

// updateScope keys single-stack update info notifications ("stack-update:<name>").
const updateScope = "stack-update:"

// RunChecks checks the stacks' sources for new commits until ctx ends.
func (s *Service) RunChecks(ctx context.Context) {
	t := time.NewTimer(firstCheckAfter)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := s.CheckUpdates(ctx); err != nil {
				s.log.Warn("stack update check failed", "error", err)
			}
			t.Reset(checkEvery)
		}
	}
}

// CheckUpdates fetches every stack's source, which approves a new commit
// that asks for nothing new, and tells the operator which stacks have
// updates waiting. A source that cannot be read is logged and keeps what was
// fetched before.
func (s *Service) CheckUpdates(ctx context.Context) ([]Stack, error) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()

	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if _, err := s.Fetch(ctx, r.Name); err != nil {
			s.log.Warn("stack source not read", "stack", r.Name, "error", err)
		}
	}
	s.notifyUpdates(ctx)
	return s.List(ctx)
}

type stackUpdateNotice struct {
	stack         string
	sig           string
	needsApproval bool
	reasons       []StackUpdateReason
	title         string
	detail        string
}

// updateNotifySignature returns a stable signature for the current pending update
// on r relative to its running generation g, or "" when r has no update waiting.
func updateNotifySignature(r store.Stack, g store.StackGeneration) string {
	needsApproval := r.FetchedRev != r.ApprovedRev
	if !needsApproval && !pending(r, g) {
		return ""
	}
	defRev := ""
	if needsApproval {
		defRev = r.FetchedRev
	} else if r.ApprovedRev != "" && g.Rev != r.ApprovedRev {
		defRev = r.ApprovedRev
	}
	hasPkg := r.NixpkgsRev != "" && g.NixpkgsRev != r.NixpkgsRev
	hasOwn := g.HostIds != r.HostIds
	return fmt.Sprintf("gen=%d|def=%s|pkg=%t|own=%t", g.ID, defRev, hasPkg, hasOwn)
}

// notifyUpdates sends one info notification (grouped when several stacks have
// unseen updates) and records each stack's notified signature so it is not
// sent again until the generation or pending update changes. Callers must hold
// s.checkMu.
func (s *Service) notifyUpdates(ctx context.Context) {
	if s.notifier == nil {
		return
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return
	}
	var notices []stackUpdateNotice
	for _, r := range rows {
		g, err := s.generation(ctx, r)
		if err != nil || g == nil {
			continue // never built: nothing is out of date yet
		}
		if n, ok := s.stackUpdateNoticeFor(r, *g); ok {
			notices = append(notices, n)
		}
	}
	if len(notices) == 0 {
		return
	}

	var msg notifications.Message
	if len(notices) == 1 {
		n := notices[0]
		msg = notifications.Message{
			Severity: notifications.Info,
			Title:    n.title,
			Body:     n.detail,
			Path:     "/stacks/" + n.stack,
			Event:    "stack.updates_available",
			Key:      updateScope + n.stack,
		}
	} else {
		ordered := make([]stackUpdateNotice, 0, len(notices))
		for _, n := range notices {
			if n.needsApproval {
				ordered = append(ordered, n)
			}
		}
		for _, n := range notices {
			if !n.needsApproval {
				ordered = append(ordered, n)
			}
		}
		lines := make([]string, len(ordered))
		for i, n := range ordered {
			lines[i] = n.title + " · " + n.detail
		}
		msg = notifications.Message{
			Severity: notifications.Info,
			Title:    groupedUpdateTitle(ordered),
			Body:     strings.Join(lines, "\n"),
			Path:     "/stacks",
			Event:    "stack.updates_available",
		}
	}

	if _, err := s.notifier.Send(ctx, msg); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
		s.log.Warn("stack update notifications not sent", "error", err)
	}
	for _, n := range notices {
		if err := s.st.Queries().SetStackNotifiedUpdate(ctx, store.SetStackNotifiedUpdateParams{
			Name: n.stack,
			Sig:  n.sig,
		}); err != nil {
			s.log.Warn("stack update notification state not saved", "stack", n.stack, "error", err)
		}
	}
}

func (s *Service) stackUpdateNoticeFor(r store.Stack, g store.StackGeneration) (stackUpdateNotice, bool) {
	sig := updateNotifySignature(r, g)
	if sig == "" || sig == r.NotifiedUpdate {
		return stackUpdateNotice{}, false
	}
	if r.FetchedRev != r.ApprovedRev {
		reasons := pendingReasons(r, g, true)
		detail := fmt.Sprintf("Commit %s asks for more than was approved.", short(r.FetchedRev))
		if fetched, err := decode(r.FetchedManifest); err == nil {
			approved, hasApproved, _ := approvedManifest(r)
			var asks []string
			for _, n := range NewGrants(approved, fetched) {
				asks = append(asks, n.Kind+" "+n.Detail)
			}
			detail = fmt.Sprintf("Commit %s asks for: %s. Approve it with `homelab stacks approve %s %s`.",
				short(r.FetchedRev), strings.Join(asks, "; "), r.Name, r.FetchedRev)
			if slices.Contains(reasons, UpdateReasonPackages) {
				if spec := nixpkgsSpec(r, approved); hasApproved && spec != "" {
					detail += fmt.Sprintf(" Packages (%s) also moved to %s.", spec, short(r.NixpkgsRev))
				} else {
					detail += fmt.Sprintf(" Packages also moved to %s.", short(r.NixpkgsRev))
				}
			}
			detail += s.waitingValues(r.Name, fetched)
		}
		return stackUpdateNotice{
			stack:         r.Name,
			sig:           sig,
			needsApproval: true,
			reasons:       reasons,
			title:         fmt.Sprintf("Stack %s has a stack definition update that needs approval", title(r)),
			detail:        detail,
		}, true
	}

	reasons := pendingReasons(r, g, false)
	hasDef := slices.Contains(reasons, UpdateReasonDefinition)
	hasPkg := slices.Contains(reasons, UpdateReasonPackages)
	hasOwn := slices.Contains(reasons, UpdateReasonOwners)

	titleText := fmt.Sprintf("Stack %s has an update", title(r))
	switch {
	case hasDef && hasPkg:
		titleText = fmt.Sprintf("Stack %s has stack definition and package updates", title(r))
	case hasDef:
		titleText = fmt.Sprintf("Stack %s has a stack definition update", title(r))
	case hasPkg:
		titleText = fmt.Sprintf("Stack %s has a package update", title(r))
	case hasOwn:
		titleText = fmt.Sprintf("Stack %s needs a rebuild", title(r))
	}

	approved, hasApproved, appErr := approvedManifest(r)
	var parts []string
	if hasDef {
		parts = append(parts, fmt.Sprintf("Stack definition moved from %s to %s (approved).", short(g.Rev), short(r.ApprovedRev)))
	}
	if hasPkg {
		if spec := nixpkgsSpec(r, approved); hasApproved && spec != "" {
			parts = append(parts, fmt.Sprintf("Packages (%s) moved from %s to %s.", spec, short(g.NixpkgsRev), short(r.NixpkgsRev)))
		} else {
			parts = append(parts, fmt.Sprintf("Packages moved from %s to %s.", short(g.NixpkgsRev), short(r.NixpkgsRev)))
		}
	}
	if hasOwn {
		parts = append(parts, fmt.Sprintf("The owners of its folders changed (now %s).", orNone(r.HostIds)))
	}
	if appErr == nil && hasApproved {
		if w := s.waitingValues(r.Name, approved); w != "" {
			parts = append(parts, strings.TrimSpace(w))
		} else {
			parts = append(parts, fmt.Sprintf("Update it with `homelab stacks update %s`.", r.Name))
		}
	} else {
		parts = append(parts, fmt.Sprintf("Update it with `homelab stacks update %s`.", r.Name))
	}
	return stackUpdateNotice{
		stack:   r.Name,
		sig:     sig,
		reasons: reasons,
		title:   titleText,
		detail:  strings.Join(parts, " "),
	}, true
}

func groupedUpdateTitle(notices []stackUpdateNotice) string {
	approvals := 0
	for _, n := range notices {
		if n.needsApproval {
			approvals++
		}
	}
	switch {
	case approvals == 1:
		return fmt.Sprintf("%d stacks have updates (1 needs approval)", len(notices))
	case approvals > 1:
		return fmt.Sprintf("%d stacks have updates (%d need approval)", len(notices), approvals)
	case allOnlyReason(notices, UpdateReasonPackages):
		return fmt.Sprintf("%d stacks have package updates", len(notices))
	case allOnlyReason(notices, UpdateReasonDefinition):
		return fmt.Sprintf("%d stacks have stack definition updates", len(notices))
	case allOnlyReason(notices, UpdateReasonOwners):
		return fmt.Sprintf("%d stacks need a rebuild", len(notices))
	default:
		return fmt.Sprintf("%d stacks have updates", len(notices))
	}
}

func allOnlyReason(notices []stackUpdateNotice, want StackUpdateReason) bool {
	for _, n := range notices {
		if len(n.reasons) != 1 || n.reasons[0] != want {
			return false
		}
	}
	return len(notices) > 0
}

// waitingValues says which variables m requires that still need a value, as
// a sentence to append to a notice's detail; "" when none do.
func (s *Service) waitingValues(name string, m Manifest) string {
	missing, err := s.missingValues(name, m)
	if err != nil || len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf(" It waits for values of %s: set them on the stack's page or with `homelab stacks var set %s <NAME> --value-stdin`, then update it.",
		strings.Join(missing, ", "), name)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
