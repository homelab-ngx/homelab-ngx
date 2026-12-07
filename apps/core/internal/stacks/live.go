package stacks

import (
	"context"
	"sync"

	"golang.org/x/sync/errgroup"
)

// stateReads bounds the systemctl calls one answer runs at a time.
const stateReads = 8

// live is what one answer reads from systemd about the containers: each
// stack's state is asked for once, however many of the answer's stacks name
// it (a stack's view shows whether each stack it is linked with runs). It
// lives for one call and is never kept, so an answer is as fresh as it was
// when every view asked systemd itself.
type live struct {
	s  *Service
	mu sync.Mutex
	of map[string]*liveState
}

type liveState struct {
	once            sync.Once
	running, frozen bool
}

func (s *Service) newLive() *live { return &live{s: s, of: map[string]*liveState{}} }

// state reports whether the stack's unit is active and whether its
// container is frozen (false when it is not running).
func (l *live) state(ctx context.Context, name string) (running, frozen bool) {
	l.mu.Lock()
	st := l.of[name]
	if st == nil {
		st = &liveState{}
		l.of[name] = st
	}
	l.mu.Unlock()
	st.once.Do(func() {
		st.running = l.s.isRunning(ctx, name)
		st.frozen = st.running && l.s.frozen(ctx, name)
	})
	return st.running, st.frozen
}

// read asks for the state of every named stack, several at a time.
func (l *live) read(ctx context.Context, names []string) {
	var g errgroup.Group
	g.SetLimit(stateReads)
	for _, name := range names {
		g.Go(func() error {
			l.state(ctx, name)
			return nil
		})
	}
	_ = g.Wait()
}
