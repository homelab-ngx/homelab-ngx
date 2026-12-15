package stacks

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/storage"
)

// RewritePaths moves the stored host paths under from to to: every stack's
// non-secret variable values and added folders. The storage calls it when an
// array made before roles moves from /var/mnt/<name> to its mount path,
// before any stack starts.
func (s *Service) RewritePaths(ctx context.Context, from, to string) error {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return err
	}
	s.varsMu.Lock()
	defer s.varsMu.Unlock()
	for _, r := range rows {
		if s.resolveState(ctx, r.Name).Status != stateOK {
			continue
		}
		f, err := s.loadVarsFile(r.Name)
		if err != nil {
			return fmt.Errorf("stack %s: %w", r.Name, err)
		}
		changed := false
		for i, v := range f.Variables {
			if v.Secret {
				continue
			}
			if n, ok := storage.Rebase(v.Value, from, to); ok {
				f.Variables[i].Value, changed = n, true
			}
		}
		for i, fo := range f.Folders {
			if n, ok := storage.Rebase(fo.Host, from, to); ok {
				f.Folders[i].Host, changed = n, true
			}
		}
		if !changed {
			continue
		}
		if err := s.saveVarsFile(r.Name, f); err != nil {
			return fmt.Errorf("stack %s: %w", r.Name, err)
		}
		s.log.Info("stack paths moved to the array's mount path", "stack", r.Name, "from", from, "to", to)
	}
	return nil
}

// partitionProblemKey is the problem a stack has while a path of it is on a
// plain partition.
func partitionProblemKey(stack string) string { return "stack-path-on-partition:" + stack }

// CheckPartitionPaths opens a problem for each stack that binds a folder on
// a plain partition (a path it had before partitions were refused; it goes
// on working), and resolves the ones that no longer do.
func (s *Service) CheckPartitionPaths(ctx context.Context) {
	if s.notifier == nil {
		return
	}
	users, err := s.FolderUsers(ctx)
	if err != nil {
		s.log.Warn("partition paths not checked", "error", err)
		return
	}
	arrays := s.arrayPaths()
	current := map[string]bool{}
	for stack, paths := range users {
		slices.Sort(paths)
		i := slices.IndexFunc(paths, func(p string) bool { return onPartition(p, arrays) })
		if i < 0 {
			continue
		}
		key := partitionProblemKey(stack)
		current[key] = true
		if _, err := s.notifier.Report(ctx, notifications.Problem{
			Key: key, Title: "Stack " + stack + " uses a directory on a partition",
			Detail: paths[i] + " is on a partition, which is for copying files only. Move it to a Pool or Cache.",
			Path:   "/stacks/" + stack, Event: "stack.path_on_partition",
			Code: notifications.CodeStackPathOnPartition, Fields: notifications.Fields{"stack": stack, "path": paths[i]},
		}); err != nil {
			s.log.Warn("partition path problem not reported", "stack", stack, "error", err)
		}
	}
	open, err := s.notifier.OpenProblems(ctx)
	if err != nil {
		return
	}
	for _, p := range open {
		if strings.HasPrefix(p.Key, partitionProblemKey("")) && !current[p.Key] {
			if _, err := s.notifier.Resolve(ctx, p.Key); err != nil {
				s.log.Warn("partition path problem not resolved", "key", p.Key, "error", err)
			}
		}
	}
}
