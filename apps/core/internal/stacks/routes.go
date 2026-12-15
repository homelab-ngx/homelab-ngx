package stacks

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"homelab-ngx.com/core/internal/store"
)

// routesEnforcer marks route grants as live (applied without restarting the
// container). Caddy rendering itself lives in internal/routes.
var routesEnforcer = grantEnforcer{
	name: "routes",
	owns: map[StackGrantKind]bool{
		GrantRoute:      true,
		GrantStorage:    false,
		GrantGPU:        false,
		GrantEgress:     false,
		GrantPort:       false,
		GrantDiscovery:  false,
		GrantAnnounce:   false,
		GrantContainers: false,
		GrantAPI:        false,
	},
}

// StackHostRoute is one host-owned route pointing at a stack, shown in the
// stack's network diagram and matched to suggested route URL variables.
type StackHostRoute struct {
	Host      string
	Port      int
	Suggested bool
	GrantKey  string
}

// StackRouteGrantInfo is one route grant from a stack's approved manifest,
// exposed to internal/routes without importing stacks there.
type StackRouteGrantInfo struct {
	Key      string
	Host     string
	Port     int
	MaxBody  string
	Declined bool
}

// StackRouteSnapshot is one installed stack's approved route grants and
// running address, read by internal/routes.
type StackRouteSnapshot struct {
	Name        string
	Approved    bool
	Running     bool
	Addr        string
	RouteGrants []StackRouteGrantInfo
}

// RouteSyncer is implemented by the host routes service (internal/routes) so
// stack approvals, grant toggles, starts, stops and removals keep host routes
// and Caddy in step.
type RouteSyncer interface {
	SyncStack(ctx context.Context, stack string) error
	StartStack(ctx context.Context, stack, addr string) error
	StopStack(ctx context.Context, stack string) error
	RemoveStack(ctx context.Context, stack string) error
	StackRoutes(ctx context.Context, stack string) []StackHostRoute
}

// UseRoutes wires the host routes service into stack lifecycle operations.
func (s *Service) UseRoutes(r RouteSyncer) { s.routes = r }

func (s *Service) syncStackRoutes(ctx context.Context, name string) error {
	if s.routes == nil {
		return nil
	}
	return s.routes.SyncStack(ctx, name)
}

func (s *Service) syncStackRoutesLogged(ctx context.Context, name string) {
	if err := s.syncStackRoutes(ctx, name); err != nil {
		s.log.Warn("host routes not synced for stack", "stack", name, "error", err)
	}
}

func (s *Service) startStackRoutes(ctx context.Context, name, addr string) error {
	if s.routes == nil {
		return nil
	}
	return s.routes.StartStack(ctx, name, addr)
}

func (s *Service) stopStackRoutes(ctx context.Context, name string) error {
	if s.routes == nil {
		return nil
	}
	return s.routes.StopStack(ctx, name)
}

func (s *Service) removeStackRoutes(ctx context.Context, name string) error {
	if s.routes == nil {
		return nil
	}
	return s.routes.RemoveStack(ctx, name)
}

func (s *Service) routeSnapshotFromRow(ctx context.Context, r store.Stack) StackRouteSnapshot {
	snap := StackRouteSnapshot{Name: r.Name}
	approved, hasApproved, err := s.approvedManifest(r)
	if err == nil && hasApproved {
		snap.Approved = true
		declined := storedDeclined(r)
		for _, rt := range grantsOf[Route](routesEnforcer.selectFrom(approved.GrantEntries())) {
			key := rt.GrantKey()
			snap.RouteGrants = append(snap.RouteGrants, StackRouteGrantInfo{
				Key:      key,
				Host:     rt.Host,
				Port:     rt.Port,
				MaxBody:  rt.MaxBody,
				Declined: slices.Contains(declined, key),
			})
		}
	}
	if r.Subnet != "" && s.isRunning(ctx, r.Name) {
		snap.Running = true
		snap.Addr = stackAddr(r.Subnet)
	}
	return snap
}

// RouteSnapshots returns every installed stack's route grants and running address.
func (s *Service) RouteSnapshots(ctx context.Context) ([]StackRouteSnapshot, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]StackRouteSnapshot, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.routeSnapshotFromRow(ctx, r))
	}
	return out, nil
}

// RouteSnapshot returns one installed stack's route grants and running address.
func (s *Service) RouteSnapshot(ctx context.Context, name string) (StackRouteSnapshot, bool, error) {
	r, err := s.st.Queries().GetStack(ctx, name)
	if errors.Is(err, sql.ErrNoRows) {
		return StackRouteSnapshot{}, false, nil
	}
	if err != nil {
		return StackRouteSnapshot{}, false, err
	}
	return s.routeSnapshotFromRow(ctx, r), true, nil
}

// DeclineRouteGrant adds grantKey to stack's declined_grants if that grant is
// present in its approved or running manifest. Called when the operator removes
// a host route seeded from a stack route grant so the next check does not bring
// it back.
func (s *Service) DeclineRouteGrant(ctx context.Context, name, grantKey string) error {
	if grantKey == "" {
		return nil
	}
	r, err := s.st.Queries().GetStack(ctx, name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	release, err := s.hold(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	r, err = s.st.Queries().GetStack(ctx, name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var manifests []Manifest
	if approved, ok, err := s.approvedManifest(r); err == nil && ok {
		manifests = append(manifests, approved)
	}
	if g, err := s.generation(ctx, r); err == nil && g != nil {
		if gm, err := s.genManifest(g); err == nil {
			manifests = append(manifests, gm)
		}
	}
	if !slices.Contains(manifestGrantKeys(manifests...), grantKey) {
		return nil
	}
	declined := storedDeclined(r)
	if slices.Contains(declined, grantKey) {
		return nil
	}
	next := liveDeclined(append(slices.Clone(declined), grantKey), manifests...)
	if err := s.st.Queries().SetStackDeclinedGrants(ctx, store.SetStackDeclinedGrantsParams{
		Name:           name,
		DeclinedGrants: encodeDeclined(next),
	}); err != nil {
		return err
	}
	s.writeLock(ctx)
	return nil
}

// writeFile replaces path atomically with exactly mode; the daemon's umask
// would otherwise hide the file from Caddy and from the stack.
func writeFile(path, content string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
