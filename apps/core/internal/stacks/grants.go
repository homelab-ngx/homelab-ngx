package stacks

import (
	"context"
	"encoding/json"
	"slices"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// Declined grants are manifest grants the operator chose not to approve,
// keyed by each grant's stable key (Grant.Key). A declined grant is not
// applied by the daemon: routes are not served, ports not forwarded, egress
// and discovery not opened, mDNS services not announced, storage paths not
// bound (and their path variables need no value), GPU and container system
// calls not granted, and declined API scopes not permitted.
//
// Choices carry over across updates. Route, port, egress, discovery and
// announce changes apply live on a running stack; storage, GPU, containers
// and API changes apply at the next restart.

// storedDeclined are the grant keys r's operator declined, as stored.
func storedDeclined(r store.Stack) []string {
	var out []string
	if r.DeclinedGrants == "" || json.Unmarshal([]byte(r.DeclinedGrants), &out) != nil {
		return nil
	}
	return out
}

func encodeDeclined(keys []string) string {
	if keys == nil {
		keys = []string{}
	}
	b, _ := json.Marshal(keys)
	return string(b)
}

// manifestGrantKeys returns the unique grant keys declared by ms, in order.
func manifestGrantKeys(ms ...Manifest) []string {
	var out []string
	for _, m := range ms {
		for _, g := range m.Grants() {
			if !slices.Contains(out, g.Key) {
				out = append(out, g.Key)
			}
		}
	}
	return out
}

// liveDeclined returns the keys from declined that appear in ms, deduplicated
// and in manifest order.
func liveDeclined(declined []string, ms ...Manifest) []string {
	out := []string{}
	if len(declined) == 0 {
		return out
	}
	for _, k := range manifestGrantKeys(ms...) {
		if slices.Contains(declined, k) {
			out = append(out, k)
		}
	}
	return out
}

// validateDeclined checks that every key in declined is a grant of at least
// one manifest in ms, and returns the deduplicated set in manifest order.
func validateDeclined(declined []string, name string, ms ...Manifest) ([]string, error) {
	allowed := manifestGrantKeys(ms...)
	for _, k := range declined {
		if !slices.Contains(allowed, k) {
			return nil, httpx.Unprocessable("unknown_grant", "stack %q has no grant %q", name, k)
		}
	}
	return liveDeclined(declined, ms...), nil
}

// filterManifest returns a copy of m with every grant whose key is in
// declined removed. Declined path variables are omitted from Variables while
// env, secret and address variables stay as declared.
func filterManifest(m Manifest, declined []string) Manifest {
	if len(declined) == 0 {
		return m
	}
	skip := make(map[string]bool, len(declined))
	for _, k := range declined {
		skip[k] = true
	}
	out := m
	if len(m.Routes) > 0 {
		routes := make([]Route, 0, len(m.Routes))
		for _, r := range m.Routes {
			if !skip[r.grantKey()] {
				routes = append(routes, r)
			}
		}
		out.Routes = routes
	}
	if len(m.Storage) > 0 {
		st := make([]Storage, 0, len(m.Storage))
		for _, s := range m.Storage {
			if !skip[s.grantKey()] {
				st = append(st, s)
			}
		}
		out.Storage = st
	}
	if len(m.Variables) > 0 {
		vars := make([]Variable, 0, len(m.Variables))
		for _, v := range m.Variables {
			if v.Kind == VarPath && skip[v.grantKey()] {
				continue
			}
			vars = append(vars, v)
		}
		out.Variables = vars
	}
	if skip["gpu"] {
		out.GPU = false
	}
	if len(m.Egress) > 0 {
		eg := make([]Egress, 0, len(m.Egress))
		for _, e := range m.Egress {
			if !skip[e.grantKey()] {
				eg = append(eg, e)
			}
		}
		out.Egress = eg
	}
	if len(m.Ports) > 0 {
		ports := make([]Port, 0, len(m.Ports))
		for _, p := range m.Ports {
			if !skip[p.grantKey()] {
				ports = append(ports, p)
			}
		}
		out.Ports = ports
	}
	if len(m.Discovery) > 0 {
		disc := make([]Discovery, 0, len(m.Discovery))
		for _, d := range m.Discovery {
			if !skip[d.grantKey()] {
				disc = append(disc, d)
			}
		}
		out.Discovery = disc
	}
	if len(m.Announce) > 0 {
		ann := make([]Announce, 0, len(m.Announce))
		for _, a := range m.Announce {
			if !skip[a.grantKey()] {
				ann = append(ann, a)
			}
		}
		out.Announce = ann
	}
	if skip["containers"] {
		out.Containers = false
	}
	if len(m.API) > 0 {
		api := make([]string, 0, len(m.API))
		for _, a := range m.API {
			if !skip["api:"+a] {
				api = append(api, a)
			}
		}
		out.API = api
	}
	return out
}

// stackDeclined returns the declined grant keys of stack name, or nil when
// the stack cannot be read.
func (s *Service) stackDeclined(ctx context.Context, name string) []string {
	r, err := s.st.Queries().GetStack(ctx, name)
	if err != nil {
		return nil
	}
	return storedDeclined(r)
}

// SetGrants replaces the stack's declined grants set. Works before and after
// the first build. Route, port, egress, discovery and announce changes apply
// live on a running stack; storage, GPU, containers and API changes apply at
// the next restart.
func (s *Service) SetGrants(ctx context.Context, name string, in StackGrantsSet) (Stack, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	fetched, err := decode(r.FetchedManifest)
	if err != nil {
		return Stack{}, err
	}
	approved, hasApproved, err := approvedManifest(r)
	if err != nil {
		return Stack{}, err
	}
	var running Manifest
	hasRunning := false
	if r.Generation != 0 {
		if running, err = s.runningManifest(ctx, r); err != nil {
			return Stack{}, err
		}
		hasRunning = true
	}
	var validManifests []Manifest
	if hasApproved {
		validManifests = append(validManifests, approved)
	}
	validManifests = append(validManifests, fetched)
	if hasRunning {
		validManifests = append(validManifests, running)
	}
	declined, err := validateDeclined(in.Declined, name, validManifests...)
	if err != nil {
		return Stack{}, err
	}
	if hasApproved {
		if err := s.portClash(ctx, name, filterManifest(approved, declined)); err != nil {
			return Stack{}, err
		}
	}
	if hasRunning {
		if err := s.portClash(ctx, name, filterManifest(running, declined)); err != nil {
			return Stack{}, err
		}
	}
	prev := storedDeclined(r)
	if err := s.st.Queries().SetStackDeclinedGrants(ctx, store.SetStackDeclinedGrantsParams{
		Name: name, DeclinedGrants: encodeDeclined(declined),
	}); err != nil {
		return Stack{}, err
	}
	if hasApproved {
		s.materializePathsLogged(name, filterManifest(approved, declined))
		s.syncAPITokenLogged(ctx, name)
		s.refreshHostIDs(ctx, name)
	}
	r.DeclinedGrants = encodeDeclined(declined)
	if err := s.applyLiveGrants(ctx, r, prev, declined); err != nil {
		return Stack{}, err
	}
	s.writeLock(ctx)
	s.log.Info("stack grants set", "stack", name, "declined", declined)
	return s.Get(ctx, name)
}

// applyLiveGrants updates Caddy routes and firewall/relay/tunnel/mDNS rules
// for a running stack when its declined grants change. Grants that need a
// container restart (storage, GPU, containers) touch nothing live and instead
// flag restart_needed.
func (s *Service) applyLiveGrants(ctx context.Context, r store.Stack, prev, next []string) error {
	if !s.isRunning(ctx, r.Name) || r.Subnet == "" {
		return nil
	}
	m, err := s.runningManifest(ctx, r)
	if err != nil {
		return err
	}
	effPrev := filterManifest(m, prev)
	effNext := filterManifest(m, next)
	if !slices.Equal(effPrev.Routes, effNext.Routes) {
		if err := s.writeRoutes(ctx, r.Name, stackAddr(r.Subnet), effNext.Routes); err != nil {
			return err
		}
	}
	if !equalNetGrants(effPrev, effNext) {
		s.netMu.Lock()
		err := s.refreshNetLocked(ctx, r.Name, false)
		s.netMu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func equalNetGrants(a, b Manifest) bool {
	if !slices.Equal(a.API, b.API) || len(a.Egress) != len(b.Egress) || len(a.Discovery) != len(b.Discovery) {
		return false
	}
	for i := range a.Egress {
		if a.Egress[i].To != b.Egress[i].To || a.Egress[i].Port != b.Egress[i].Port ||
			a.Egress[i].PortEnd != b.Egress[i].PortEnd || a.Egress[i].Proto != b.Egress[i].Proto {
			return false
		}
	}
	for i := range a.Discovery {
		if a.Discovery[i].Port != b.Discovery[i].Port || a.Discovery[i].Protocol != b.Discovery[i].Protocol {
			return false
		}
	}
	if len(a.Ports) != len(b.Ports) {
		return false
	}
	for i := range a.Ports {
		if a.Ports[i].Port != b.Ports[i].Port || a.Ports[i].Proto != b.Ports[i].Proto ||
			a.Ports[i].To != b.Ports[i].To || !slices.Equal(a.Ports[i].From, b.Ports[i].From) {
			return false
		}
	}
	if len(a.Announce) != len(b.Announce) {
		return false
	}
	for i := range a.Announce {
		if !a.Announce[i].equal(b.Announce[i]) {
			return false
		}
	}
	return true
}

func toStackGrantFields(fields []GrantField) []StackGrantField {
	out := make([]StackGrantField, len(fields))
	for i, f := range fields {
		out[i] = StackGrantField{Name: f.Name, Value: f.Value}
	}
	return out
}

func toStackGrant(g Grant) StackGrant {
	return StackGrant{
		Key:             g.Key,
		Kind:            StackGrantKind(g.Kind),
		Subject:         g.Subject,
		Fields:          toStackGrantFields(g.Fields),
		Reason:          g.Reason,
		MayFail:         g.MayFail(),
		RequiresRestart: g.RequiresRestart(),
	}
}

func grantFieldVal(g Grant, name string) (string, bool) {
	for _, f := range g.Fields {
		if f.Name == name {
			return f.Value, true
		}
	}
	return "", false
}

func sameGrantFields(a, b []GrantField) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func unchangedFieldChanges(fields []GrantField) []StackGrantFieldChange {
	out := make([]StackGrantFieldChange, len(fields))
	for i, f := range fields {
		out[i] = StackGrantFieldChange{Name: f.Name, Value: f.Value}
	}
	return out
}

func diffGrantFields(oldF, newF []GrantField) []StackGrantFieldChange {
	oldByName := make(map[string]string, len(oldF))
	for _, f := range oldF {
		oldByName[f.Name] = f.Value
	}
	newByName := make(map[string]bool, len(newF))
	out := make([]StackGrantFieldChange, 0, len(newF)+len(oldF))
	for _, f := range newF {
		newByName[f.Name] = true
		if prev, ok := oldByName[f.Name]; ok {
			if prev != f.Value {
				p := prev
				out = append(out, StackGrantFieldChange{Name: f.Name, Value: f.Value, Old: &p})
			} else {
				out = append(out, StackGrantFieldChange{Name: f.Name, Value: f.Value})
			}
		} else {
			empty := ""
			out = append(out, StackGrantFieldChange{Name: f.Name, Value: f.Value, Old: &empty})
		}
	}
	for _, f := range oldF {
		if !newByName[f.Name] {
			prev := f.Value
			out = append(out, StackGrantFieldChange{Name: f.Name, Value: "", Old: &prev})
		}
	}
	return out
}

// grantChanges returns the grant differences between approved and next, per
// field: added, changed (with old and new on each changed field), and removed.
// Grants match first on exact key, then among remaining grants on (kind,
// subject), so a renamed announce entry shows as one changed row rather than
// one added and one removed.
func grantChanges(approved, next Manifest) []StackGrantChange {
	oldGrants := approved.Grants()
	newGrants := next.Grants()
	needSet := make(map[string]bool)
	for _, g := range NewGrants(approved, next) {
		needSet[g.Key] = true
	}

	matchedOld := make([]bool, len(oldGrants))
	matchedNew := make([]bool, len(newGrants))
	// changeByNew holds the change for newGrants[j], if any.
	changeByNew := make([]*StackGrantChange, len(newGrants))

	recordChanged := func(i, j int) {
		oldG, newG := oldGrants[i], newGrants[j]
		if oldG.Subject == newG.Subject && sameGrantFields(oldG.Fields, newG.Fields) && !needSet[newG.Key] {
			return
		}
		changeByNew[j] = &StackGrantChange{
			Change:          GrantChangeChanged,
			Key:             newG.Key,
			Kind:            StackGrantKind(newG.Kind),
			Subject:         newG.Subject,
			Fields:          diffGrantFields(oldG.Fields, newG.Fields),
			Reason:          newG.Reason,
			MayFail:         newG.MayFail(),
			RequiresRestart: newG.RequiresRestart(),
			NeedsApproval:   needSet[newG.Key],
		}
	}

	// Pass 1: exact key match.
	oldByKey := make(map[string]int, len(oldGrants))
	for i, g := range oldGrants {
		oldByKey[g.Key] = i
	}
	for j, newG := range newGrants {
		if i, ok := oldByKey[newG.Key]; ok && !matchedOld[i] {
			matchedOld[i] = true
			matchedNew[j] = true
			recordChanged(i, j)
		}
	}

	// Pass 2: match remaining grants by (kind, subject).
	type kindSubject struct{ kind, subject string }
	oldByKS := make(map[kindSubject][]int)
	for i, g := range oldGrants {
		if !matchedOld[i] {
			ks := kindSubject{g.Kind, g.Subject}
			oldByKS[ks] = append(oldByKS[ks], i)
		}
	}
	for j, newG := range newGrants {
		if matchedNew[j] {
			continue
		}
		ks := kindSubject{newG.Kind, newG.Subject}
		if queue := oldByKS[ks]; len(queue) > 0 {
			i := queue[0]
			oldByKS[ks] = queue[1:]
			matchedOld[i] = true
			matchedNew[j] = true
			recordChanged(i, j)
		}
	}

	// Pass 3: match remaining storage grants on the same mount (e.g. fixed
	// storage migrating to a path variable at the same mount).
	oldByMount := make(map[string]int)
	for i, g := range oldGrants {
		if !matchedOld[i] && g.Kind == GrantStorage {
			if m, ok := grantFieldVal(g, "mount"); ok {
				oldByMount[m] = i
			}
		}
	}
	for j, newG := range newGrants {
		if matchedNew[j] || newG.Kind != GrantStorage {
			continue
		}
		if m, ok := grantFieldVal(newG, "mount"); ok {
			if i, found := oldByMount[m]; found && !matchedOld[i] {
				matchedOld[i] = true
				matchedNew[j] = true
				oldMode, _ := grantFieldVal(oldGrants[i], "mode")
				newMode, _ := grantFieldVal(newG, "mode")
				// An equivalent storage-to-path-variable migration asks for
				// nothing new and drops nothing.
				if !needSet[newG.Key] && oldMode == newMode {
					continue
				}
				recordChanged(i, j)
			}
		}
	}

	out := []StackGrantChange{}
	for j, newG := range newGrants {
		if ch := changeByNew[j]; ch != nil {
			out = append(out, *ch)
		} else if !matchedNew[j] {
			out = append(out, StackGrantChange{
				Change:          GrantChangeAdded,
				Key:             newG.Key,
				Kind:            StackGrantKind(newG.Kind),
				Subject:         newG.Subject,
				Fields:          unchangedFieldChanges(newG.Fields),
				Reason:          newG.Reason,
				MayFail:         newG.MayFail(),
				RequiresRestart: newG.RequiresRestart(),
				NeedsApproval:   needSet[newG.Key],
			})
		}
	}
	for i, oldG := range oldGrants {
		if !matchedOld[i] {
			out = append(out, StackGrantChange{
				Change:          GrantChangeRemoved,
				Key:             oldG.Key,
				Kind:            StackGrantKind(oldG.Kind),
				Subject:         oldG.Subject,
				Fields:          unchangedFieldChanges(oldG.Fields),
				Reason:          oldG.Reason,
				MayFail:         oldG.MayFail(),
				RequiresRestart: oldG.RequiresRestart(),
			})
		}
	}
	return out
}
