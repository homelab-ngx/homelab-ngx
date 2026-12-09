package stacks

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// stateReads bounds the per-container unit reads one Units refresh runs at a
// time.
const stateReads = 8

// containerState is systemd's runtime state of one stack container.
type containerState struct {
	running, frozen bool
	startedAt       time.Time
}

// live is what one answer reads from systemd about the containers: each
// stack's state is read once in a batch, however many of the answer's stacks
// name it (a stack's view shows whether each stack it is linked with runs).
// It lives for one call and is never kept, so an answer is as fresh as it
// was when every view asked systemd itself.
type live struct {
	s  *Service
	mu sync.Mutex
	of map[string]containerState
}

func (s *Service) newLive() *live { return &live{s: s, of: map[string]containerState{}} }

// state reports whether the stack's unit is active and whether its
// container is frozen (false when it is not running).
func (l *live) state(ctx context.Context, name string) (running, frozen bool) {
	st := l.container(ctx, name)
	return st.running, st.frozen
}

// container returns systemd's cached runtime state for name.
func (l *live) container(ctx context.Context, name string) containerState {
	l.mu.Lock()
	st, ok := l.of[name]
	l.mu.Unlock()
	if ok {
		return st
	}
	l.read(ctx, []string{name})
	l.mu.Lock()
	st = l.of[name]
	l.mu.Unlock()
	return st
}

// read loads the state of every named stack not already in l in one batch.
func (l *live) read(ctx context.Context, names []string) {
	l.mu.Lock()
	var unread []string
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, have := l.of[name]; have {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		unread = append(unread, name)
	}
	l.mu.Unlock()
	if len(unread) == 0 {
		return
	}
	got := l.s.containerStates(ctx, unread)
	l.mu.Lock()
	for _, name := range unread {
		l.of[name] = got[name]
	}
	l.mu.Unlock()
}

// containerStates reads running and frozen for all named stacks in one batch:
// over D-Bus on a host, or with at most two batched systemctl calls otherwise.
func (s *Service) containerStates(ctx context.Context, names []string) map[string]containerState {
	if len(names) == 0 {
		return map[string]containerState{}
	}
	if s.bus != nil {
		got, err := s.bus.containerStates(ctx, names)
		if err == nil {
			return got
		}
		s.log.Warn("reading stack states over D-Bus failed, falling back to systemctl", "error", err)
	}
	return s.containerStatesExec(ctx, names)
}

// containerStatesExec reads running and frozen for all named stacks with one
// `systemctl is-active` call and, when any stack runs, one `systemctl show`
// call for their scopes.
func (s *Service) containerStatesExec(ctx context.Context, names []string) map[string]containerState {
	out := make(map[string]containerState, len(names))
	args := make([]string, 0, len(names)+1)
	args = append(args, "is-active")
	for _, name := range names {
		args = append(args, unitName(name))
	}
	res, _ := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "systemctl", Args: args, ExpectExit: []int{3, 4},
	})
	var runningNames []string
	trimmed := strings.TrimSpace(res.Stdout)
	if trimmed != "" {
		lines := strings.Split(trimmed, "\n")
		if len(lines) == len(names) {
			for i, name := range names {
				if strings.TrimSpace(lines[i]) == "active" {
					out[name] = containerState{running: true}
					runningNames = append(runningNames, name)
				}
			}
		} else {
			for _, name := range names {
				if s.unitStateExec(ctx, name) == "active" {
					out[name] = containerState{running: true}
					runningNames = append(runningNames, name)
				}
			}
		}
	}
	if len(runningNames) == 0 {
		return out
	}
	showArgs := make([]string, 0, len(runningNames)*2+4)
	showArgs = append(showArgs, "show", "--property=Id,FreezerState,ActiveEnterTimestamp", "--timestamp=unix", "--")
	for _, name := range runningNames {
		showArgs = append(showArgs, scopeName(name), unitName(name))
	}
	showRes, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "systemctl", Args: showArgs,
	})
	if err != nil {
		return out
	}
	for _, block := range strings.Split(strings.TrimSpace(showRes.Stdout), "\n\n") {
		var id, fs, ts string
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				id = v
			case "FreezerState":
				fs = v
			case "ActiveEnterTimestamp":
				ts = v
			}
		}
		if name, ok := strings.CutSuffix(id, ".scope"); ok {
			if st, exists := out[name]; exists {
				if fs == "frozen" || fs == "freezing" {
					st.frozen = true
				}
				if st.startedAt.IsZero() {
					if sec, err := strconv.ParseInt(strings.TrimPrefix(ts, "@"), 10, 64); err == nil && sec > 0 {
						st.startedAt = time.Unix(sec, 0).UTC()
					}
				}
				out[name] = st
			}
		} else if rest, ok := strings.CutPrefix(id, "homelab-stack-"); ok {
			if name, ok := strings.CutSuffix(rest, ".service"); ok {
				if st, exists := out[name]; exists {
					if sec, err := strconv.ParseInt(strings.TrimPrefix(ts, "@"), 10, 64); err == nil && sec > 0 {
						st.startedAt = time.Unix(sec, 0).UTC()
					}
					out[name] = st
				}
			}
		}
	}
	return out
}
