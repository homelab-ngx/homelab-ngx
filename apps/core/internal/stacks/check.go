package stacks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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

// staleAfter is how long a running stack's dependency-only update may wait
// before the operator hears of it once: such an update is never notified
// on its own, and quiet updates may be off.
const staleAfter = 30 * 24 * time.Hour

// RunChecks checks the stacks' sources for new commits until ctx ends.
func (s *Service) RunChecks(ctx context.Context) {
	t := time.NewTimer(firstCheckAfter)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := s.checkUpdates(ctx, true); err != nil {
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
	return s.checkUpdates(ctx, false)
}

// checkUpdates is CheckUpdates. readVersions: the scheduled check, which
// also evaluates the stacks whose nixpkgs moved to read their apps'
// versions (appversions.go), one after another. An update whose versions
// are not read yet is not notified until they are.
func (s *Service) checkUpdates(ctx context.Context, readVersions bool) ([]Stack, error) {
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
	if readVersions {
		for _, r := range rows {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s.refreshAppVersions(ctx, r.Name)
		}
	}
	s.trackDependencies(ctx)
	// A channel that moved gets its base built before a quiet update moves
	// a stack to it, and before the operator's next update.
	s.prepareBasesSoon(ctx)
	s.notifyUpdates(ctx)
	return s.List(ctx)
}

// trackDependencies records when each stack's dependency-only update began
// to wait, and forgets it once none waits.
func (s *Service) trackDependencies(ctx context.Context) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return
	}
	for _, r := range rows {
		waits := false
		if g, err := s.generation(ctx, r); err == nil && g != nil {
			waits = slices.Contains(pendingReasons(r, *g, r.FetchedRev != r.ApprovedRev), UpdateReasonDependencies)
		}
		since := r.DependenciesSince
		switch {
		case waits && since == 0:
			since = s.now().UnixMilli()
		case !waits:
			since = 0
		}
		if since != r.DependenciesSince {
			if err := s.st.Queries().SetStackDependenciesSince(ctx, store.SetStackDependenciesSinceParams{Name: r.Name, Since: since}); err != nil {
				s.log.Warn("stack dependency update time not stored", "stack", r.Name, "error", err)
			}
		}
	}
}

// staleDependencies reports whether r, running, has had a dependency-only
// update waiting for longer than staleAfter.
func (s *Service) staleDependencies(r store.Stack, running bool) bool {
	return running && r.DependenciesSince != 0 && s.now().Sub(time.UnixMilli(r.DependenciesSince)) > staleAfter
}

type stackUpdateNotice struct {
	stack         string
	sig           string
	needsApproval bool
	reasons       []StackUpdateReason
	title         string
	detail        string
	appCheckFails bool
	label         string
}

// fields is the notice's notification fields.
func (n stackUpdateNotice) fields() notifications.Fields {
	reasons := make([]string, len(n.reasons))
	for i, r := range n.reasons {
		reasons[i] = string(r)
	}
	f := notifications.Fields{"stack": n.stack, "reasons": strings.Join(reasons, ",")}
	if n.label != "" {
		f["label"] = n.label
	}
	if n.needsApproval {
		f["approval"] = "true"
	}
	if n.appCheckFails {
		f["app_check"] = "fails"
	}
	return f
}

// updateNotifySignature returns a stable signature for the current pending update
// on r relative to its running generation g, or "" when r has nothing to
// notify. A dependency-only update has nothing, until it is stale (a
// running stack's that waited past staleAfter): it is applied quietly or
// waits for the operator's next update. An app update is in it by the
// versions it brings, so the next app version is notified again while a
// moved channel that brings the same ones is not.
func updateNotifySignature(r store.Stack, g store.StackGeneration, stale bool) string {
	needsApproval := r.FetchedRev != r.ApprovedRev
	reasons := pendingReasons(r, g, needsApproval)
	hasPkg := slices.Contains(reasons, UpdateReasonPackages)
	hasOwn := slices.Contains(reasons, UpdateReasonOwners)
	changes, compare := appChanges(r, g)
	fails := false
	if compare == appPending {
		// Its apps' versions are read at the next scheduled check, which
		// says whether this is worth a notice. Reads that keep failing are
		// told once.
		hasPkg = false
		fails = appCheckFails(r, g)
	}
	stale = stale && slices.Contains(reasons, UpdateReasonDependencies)
	if !slices.Contains(reasons, UpdateReasonDefinition) && !hasPkg && !hasOwn && len(changes) == 0 && !stale && !fails {
		return ""
	}
	defRev := ""
	if needsApproval {
		defRev = r.FetchedRev
	} else if r.ApprovedRev != "" && g.Rev != r.ApprovedRev {
		defRev = r.ApprovedRev
	}
	// The same form as before app versions, so a stack that names none
	// is not notified again for what it was notified of.
	sig := fmt.Sprintf("gen=%d|def=%s|pkg=%t|own=%t", g.ID, defRev, hasPkg, hasOwn)
	if len(changes) > 0 {
		apps := make([]string, len(changes))
		for i, c := range changes {
			apps[i] = c.Package + "=" + c.To
		}
		sig += "|app=" + strings.Join(apps, ",")
	}
	if stale {
		sig += "|stale"
	}
	if fails {
		sig += "|appfail"
	}
	return sig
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
		if n, ok := s.stackUpdateNoticeFor(r, *g, s.staleDependencies(r, s.isRunning(ctx, r.Name))); ok {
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
			Code:     notifications.CodeStackUpdateAvailable,
			Fields:   n.fields(),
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
			Code:     notifications.CodeStackUpdatesAvailable,
			Fields:   notifications.Fields{"count": strconv.Itoa(len(ordered)), "approvals": strconv.Itoa(approvalCount(ordered))},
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

func (s *Service) stackUpdateNoticeFor(r store.Stack, g store.StackGeneration, stale bool) (stackUpdateNotice, bool) {
	sig := updateNotifySignature(r, g, stale)
	if sig == "" || sig == r.NotifiedUpdate {
		return stackUpdateNotice{}, false
	}
	if r.FetchedRev != r.ApprovedRev {
		reasons := pendingReasons(r, g, true)
		detail := fmt.Sprintf("Commit %s asks for more than was approved.", short(r.FetchedRev))
		if fetched, err := s.fetchedManifest(r); err == nil {
			approved, hasApproved, _ := s.approvedManifest(r)
			var asks []string
			for _, n := range NewGrants(approved, fetched) {
				asks = append(asks, n.Kind+" "+n.Summary())
			}
			for _, svc := range NewServices(approved, fetched) {
				label := svc.Label
				if label == "" {
					label = svc.Unit
				}
				asks = append(asks, "service "+label)
			}
			detail = fmt.Sprintf("Commit %s asks for: %s. Approve it with `homelab stacks approve %s %s`.",
				short(r.FetchedRev), strings.Join(asks, "; "), r.Name, r.FetchedRev)
			if changes, c := appChanges(r, g); c == appKnown && len(changes) > 0 {
				detail += fmt.Sprintf(" Packages also moved to %s, with %s.", short(r.NixpkgsRev), appChangeText(changes))
			} else if slices.Contains(reasons, UpdateReasonPackages) {
				if spec := nixpkgsSpec(r, approved); hasApproved && spec != "" {
					detail += fmt.Sprintf(" Packages (%s) also moved to %s.", spec, short(r.NixpkgsRev))
				} else {
					detail += fmt.Sprintf(" Packages also moved to %s.", short(r.NixpkgsRev))
				}
			}
			detail += s.waitingValues(r.Name, fetched, viewEnabledRow(r, fetched).declined)
		}
		return stackUpdateNotice{
			stack:         r.Name,
			sig:           sig,
			needsApproval: true,
			reasons:       reasons,
			label:         r.Label,
			title:         fmt.Sprintf("Stack %s has a stack definition update that needs approval", title(r)),
			detail:        detail,
		}, true
	}

	reasons := pendingReasons(r, g, false)
	hasDef := slices.Contains(reasons, UpdateReasonDefinition)
	hasPkg := slices.Contains(reasons, UpdateReasonPackages)
	hasOwn := slices.Contains(reasons, UpdateReasonOwners)
	hasDeps := slices.Contains(reasons, UpdateReasonDependencies)
	var changes []StackAppUpdate
	if slices.Contains(reasons, UpdateReasonApp) {
		changes, _ = appChanges(r, g)
	}
	hasApp := len(changes) > 0
	fails := false
	if _, c := appChanges(r, g); c == appPending {
		hasPkg = false
		fails = appCheckFails(r, g)
	}

	titleText := fmt.Sprintf("Stack %s has an update", title(r))
	switch {
	case hasApp && !hasDef:
		titleText = appUpdateTitle(r, changes)
	case hasDef && (hasPkg || hasApp):
		titleText = fmt.Sprintf("Stack %s has stack definition and package updates", title(r))
	case hasDef:
		titleText = fmt.Sprintf("Stack %s has a stack definition update", title(r))
	case hasPkg:
		titleText = fmt.Sprintf("Stack %s has a package update", title(r))
	case hasOwn:
		titleText = fmt.Sprintf("Stack %s needs a rebuild", title(r))
	case fails:
		titleText = fmt.Sprintf("Stack %s: its app version check fails", title(r))
	case hasDeps:
		titleText = fmt.Sprintf("Stack %s has had dependency updates waiting for a month", title(r))
	}

	approved, hasApproved, appErr := s.approvedManifest(r)
	var parts []string
	if hasDef {
		parts = append(parts, fmt.Sprintf("Stack definition moved from %s to %s (approved).", short(g.Rev), short(r.ApprovedRev)))
	}
	if fails {
		parts = append(parts, fmt.Sprintf("The versions of the apps it names could not be read for %d checks: %s. The check tries again every 6 hours.",
			appFailLimit, appFailReason(r, g)))
	}
	if hasPkg || hasApp || hasDeps || fails {
		if spec := nixpkgsSpec(r, approved); hasApproved && spec != "" {
			parts = append(parts, fmt.Sprintf("Packages (%s) moved from %s to %s.", spec, short(g.NixpkgsRev), short(r.NixpkgsRev)))
		} else {
			parts = append(parts, fmt.Sprintf("Packages moved from %s to %s.", short(g.NixpkgsRev), short(r.NixpkgsRev)))
		}
	}
	switch {
	case hasApp:
		parts = append(parts, fmt.Sprintf("It brings %s.", appChangeText(changes)))
	case hasDeps:
		parts = append(parts, "No app it names changes version; only dependencies do.")
	}
	if hasOwn {
		parts = append(parts, fmt.Sprintf("The owners of its folders changed (now %s).", orNone(r.HostIds)))
	}
	if appErr == nil && hasApproved {
		if w := s.waitingValues(r.Name, approved, viewEnabledRow(r, approved).declined); w != "" {
			parts = append(parts, strings.TrimSpace(w))
		} else {
			parts = append(parts, fmt.Sprintf("Update it with `homelab stacks update %s`.", r.Name))
		}
	} else {
		parts = append(parts, fmt.Sprintf("Update it with `homelab stacks update %s`.", r.Name))
	}
	return stackUpdateNotice{
		stack:         r.Name,
		sig:           sig,
		reasons:       reasons,
		title:         titleText,
		detail:        strings.Join(parts, " "),
		appCheckFails: fails,
		label:         r.Label,
	}, true
}

// appUpdateTitle names what an app update brings, such as "Mealie 3.31 →
// 3.32": the stack's title stands for its app when it names one, and each
// app is named when it names more.
func appUpdateTitle(r store.Stack, changes []StackAppUpdate) string {
	var m Manifest
	if r.ApprovedRev != "" {
		m, _ = readStored(r.ApprovedManifest, r.ApprovedMinVersion, "", "")
	}
	if len(m.appPackages()) == 1 && len(changes) == 1 {
		return fmt.Sprintf("%s %s → %s", capitalize(title(r)), changes[0].From, changes[0].To)
	}
	return fmt.Sprintf("%s: %s", capitalize(title(r)), appChangeText(changes))
}

// capitalize upper-cases the first letter of a stack's name, as a title.
func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// approvalCount is how many of notices need approval.
func approvalCount(notices []stackUpdateNotice) int {
	approvals := 0
	for _, n := range notices {
		if n.needsApproval {
			approvals++
		}
	}
	return approvals
}

func groupedUpdateTitle(notices []stackUpdateNotice) string {
	approvals := approvalCount(notices)
	switch {
	case approvals == 1:
		return fmt.Sprintf("%d stacks have updates (1 needs approval)", len(notices))
	case approvals > 1:
		return fmt.Sprintf("%d stacks have updates (%d need approval)", len(notices), approvals)
	case allOnlyReason(notices, UpdateReasonPackages):
		return fmt.Sprintf("%d stacks have package updates", len(notices))
	case allOnlyReason(notices, UpdateReasonApp):
		return fmt.Sprintf("%d stacks have app updates", len(notices))
	case allOnlyReason(notices, UpdateReasonDependencies):
		return fmt.Sprintf("%d stacks have had dependency updates waiting for a month", len(notices))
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
func (s *Service) waitingValues(name string, m Manifest, declined []string) string {
	missing, err := s.missingValues(name, m, declined)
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
