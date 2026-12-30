package stacks

import (
	"context"
	"strconv"
	"time"

	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/store"
)

// keepGenerations is how many healthy generations a stack keeps to go
// back to, besides the one it runs.
const keepGenerations = 2

type StoreGate = nixbuild.StoreGate
type NixStore = nixbuild.NixStore
type DiskPart = nixbuild.DiskPart
type DiskPartKind = nixbuild.DiskPartKind

const (
	DiskPartStackData = nixbuild.DiskPartStackData
	DiskPartLogs      = nixbuild.DiskPartLogs
	DiskPartCaches    = nixbuild.DiskPartCaches
	DiskPartMachines  = nixbuild.DiskPartMachines
	DiskPartUpdates   = nixbuild.DiskPartUpdates
)

func NewStoreGate(delay time.Duration) *StoreGate { return nixbuild.NewStoreGate(delay) }

func (s *Service) storeConfig() nixbuild.StoreConfig {
	return nixbuild.StoreConfig{
		StoreDir: s.host.StoreDir, StoreFile: s.host.StoreFile, StoreDataDir: s.host.StoreDataDir,
		StateDir: s.host.StateDir, BuildsDir: s.host.BuildsDir, BasesDir: s.host.BasesDir,
		Gate: s.gate, Runner: s.r, Log: s.log, Now: s.now, TimeZone: s.timeZone,
		Background: func() context.Context {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.ctx
		},
		RootNixpkgs: s.rootNixpkgs, UnrootNixpkgs: s.unrootNixpkgs,
		Env: func() []string { return nixEnv(s.host.GitHubTokenFiles) },
	}
}

func (s *Service) NixStore(ctx context.Context) NixStore { return s.nixStore.NixStore(ctx) }
func (s *Service) WatchStore(ctx context.Context)        { s.nixStore.WatchStore(ctx) }

// StoreGate returns the Nix store gate coordinating builds and garbage
// collection for this service, so draft builds share it.
func (s *Service) StoreGate() *StoreGate { return s.gate }

// prune takes the generations a stack no longer keeps out of its profile
// and the database: all but the one it runs and the newest keepGenerations
// healthy others. It returns how many went.
func (s *Service) prune(ctx context.Context, name string) int {
	r, err := s.row(ctx, name)
	if err != nil {
		return 0
	}
	// An interrupted operation still names the generation it goes back to.
	if r.OpKind != "" {
		return 0
	}
	gens, err := s.st.Queries().ListStackGenerations(ctx, name)
	if err != nil {
		s.log.Warn("stack generations not read", "stack", name, "error", err)
		return 0
	}
	var drop []int64
	kept := 0
	for _, g := range gens { // newest first
		switch {
		case g.ID == r.Generation:
		case g.Failed == 0 && kept < keepGenerations:
			kept++
		default:
			drop = append(drop, g.ID)
		}
	}
	if len(drop) == 0 {
		return 0
	}
	args := []string{"--profile", s.profile(name), "--delete-generations"}
	for _, id := range drop {
		args = append(args, strconv.FormatInt(id, 10))
	}
	if _, err := s.run(ctx, 5*time.Minute, "nix-env", args...); err != nil {
		s.log.Warn("old stack generations not removed", "stack", name, "error", err)
		return 0
	}
	for _, id := range drop {
		if err := s.st.Queries().DeleteStackGeneration(ctx, store.DeleteStackGenerationParams{Stack: name, ID: id}); err != nil {
			s.log.Warn("stack generation not forgotten", "stack", name, "generation", id, "error", err)
		}
	}
	s.log.Info("removed old stack generations", "stack", name, "generations", drop)
	return len(drop)
}

// tidy runs after an operation that may have built: the stack's old
// generations go, and the store is collected.
func (s *Service) tidy(ctx context.Context, name, kind string) {
	n := s.prune(ctx, name)
	// A stack that moved to its channel's commit may leave a base no stack
	// wants; it goes with this collection.
	s.sweepBasesNow(ctx)
	// A start builds only a stack that has no generation yet.
	if n > 0 || kind != opStart {
		s.nixStore.CollectSoon()
	}
}
