package stacks

import (
	"context"
	"slices"
	"sort"

	"homelab-ngx.com/core/internal/nixbuild"
)

type StackBase = nixbuild.StackBase
type StackBaseState = nixbuild.StackBaseState

const (
	BaseQueued   = nixbuild.BaseQueued
	BaseBuilding = nixbuild.BaseBuilding
	BaseReady    = nixbuild.BaseReady
	BaseFailed   = nixbuild.BaseFailed
	BaseLowDisk  = nixbuild.BaseLowDisk
)

func (s *Service) Bases() []StackBase { return s.nixStore.Bases() }

// wantedBases are the bases the stacks want now, sorted: one for each
// channel commit a stack following it is to be built with and does not run
// yet.
func (s *Service) wantedBases(ctx context.Context) ([]nixbuild.BasePair, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	var bases []nixbuild.BasePair
	for _, r := range rows {
		g, err := s.generation(ctx, r)
		if err != nil || !commitRE.MatchString(r.NixpkgsRev) {
			continue
		}
		m, ok, err := s.approvedManifest(r)
		if err != nil || !ok {
			continue
		}
		spec := nixpkgsSpec(r, m)
		if !channelRE.MatchString(spec) || (g != nil && g.NixpkgsRev == r.NixpkgsRev) {
			continue
		}
		bases = append(bases, nixbuild.BasePair{Channel: spec, Rev: r.NixpkgsRev})
	}
	sort.Slice(bases, func(i, j int) bool {
		if bases[i].Channel != bases[j].Channel {
			return bases[i].Channel < bases[j].Channel
		}
		return bases[i].Rev < bases[j].Rev
	})
	bases = slices.Compact(bases)
	// Two channels at one commit (a release as it branches off) share it.
	var out []nixbuild.BasePair
	for _, b := range bases {
		if !slices.ContainsFunc(out, func(o nixbuild.BasePair) bool { return o.Rev == b.Rev }) {
			out = append(out, b)
		}
	}
	return out, nil
}

// prepareBasesSoon queues the bases the stacks want and builds them in the
// background.
func (s *Service) prepareBasesSoon(ctx context.Context) {
	if s.host.BasesDir == "" {
		return
	}
	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	// Before the stacks start (StartWanted) there is no background context
	// yet: the next check queues them.
	if bg == nil {
		return
	}
	bases, err := s.wantedBases(ctx)
	if err != nil {
		s.log.Warn("stack bases not looked at", "error", err)
		return
	}
	s.nixStore.PrepareBases(bg, bases)
}

// sweepBasesNow drops what no stack wants any more: after a stack moved
// to its commit, before the collection.
func (s *Service) sweepBasesNow(ctx context.Context) {
	if s.host.BasesDir == "" {
		return
	}
	bases, err := s.wantedBases(ctx)
	if err != nil {
		return
	}
	s.nixStore.SweepBases(bases)
}
