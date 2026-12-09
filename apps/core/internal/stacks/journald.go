package stacks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// The host's memory profile sets how often the stacks' journals sync to
// disk. The drop-in sits in the stack's net directory, which every stack
// has bound at /run/homelab/net; stack-base.nix links it into
// /etc/systemd/journald.conf.d. A stack built on an older base ignores it.
const journaldFileName = "journald.conf"

func journaldFileAt(stateDir string) string {
	return filepath.Join(netDirAt(stateDir), journaldFileName)
}

// defaultJournald keeps journald's own settings.
const defaultJournald = "[Journal]\n"

// UseJournald gives the service the stacks' journald drop-in. Call it
// before the stacks start.
func (s *Service) UseJournald(f func() string) {
	s.mu.Lock()
	s.journaldFn = f
	s.mu.Unlock()
}

func (s *Service) journaldConf() string {
	s.mu.Lock()
	f := s.journaldFn
	s.mu.Unlock()
	if f == nil {
		return defaultJournald
	}
	return f()
}

// writeJournald writes the stack's drop-in; it reports whether the file
// changed. Written on every boot, beside the hosts file.
func (s *Service) writeJournald(stateDir string) (bool, error) {
	want := []byte(s.journaldConf())
	p := journaldFileAt(stateDir)
	if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, want) {
		return false, nil
	}
	if err := mkdirs(0o755, netDirAt(stateDir)); err != nil {
		return false, err
	}
	return true, writeAtomic(p, want, 0o644)
}

// RefreshJournald writes the drop-in for every stack whose state directory
// is writable now, and has the running stacks' journald read it again
// where it changed. A stack that cannot be reached takes it at its next
// start.
func (s *Service) RefreshJournald(ctx context.Context) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("list the stacks for their journald settings", "error", err)
		return
	}
	for _, r := range rows {
		dir, err := s.stateDirWrite(ctx, r.Name)
		if err != nil {
			continue
		}
		changed, err := s.writeJournald(dir)
		if err != nil {
			s.log.Warn("write the stack's journald settings", "stack", r.Name, "error", err)
			continue
		}
		if !changed || !s.isRunning(ctx, r.Name) {
			continue
		}
		if _, err := s.r.Run(ctx, cmdrunner.Cmd{
			Module: "stacks", Name: "systemctl", Args: []string{"-M", r.Name, "try-reload-or-restart", "systemd-journald.service"},
		}); err != nil {
			s.log.Warn("reload the stack's journald", "stack", r.Name, "error", err)
		}
	}
}
