package stacks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/store"
)

// CommitOrder describes how a backup snapshot's commit stands relative to the
// stack's installed commit (D13).
type CommitOrder int

const (
	CommitSameOrOlder CommitOrder = iota
	CommitNewer
)

// CheckRestoreCommit refuses data from a newer stack commit than the installed
// stack unless restoreVersion is true (D13). "Newer" is decided by git ancestry
// of the two commits in the stack's repo; when that cannot be read, by the
// commit dates (falling back to backupTakenAt vs the installed generation/approval
// timestamp).
func (s *Service) CheckRestoreCommit(ctx context.Context, name, backupRev string, backupTakenAt time.Time, restoreVersion bool) error {
	if restoreVersion {
		return nil
	}
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	installedRev, _ := s.installedCommit(ctx, r)
	backupRev = strings.TrimSpace(backupRev)
	if installedRev == "" || backupRev == "" || installedRev == backupRev {
		return nil
	}
	cmp := s.compareCommits
	if cmp == nil {
		cmp = s.defaultCompareCommits
	}
	order, err := cmp(ctx, r, installedRev, backupRev, backupTakenAt)
	if err != nil {
		return err
	}
	if order == CommitNewer {
		return httpx.Conflict("newer_stack_version",
			"backup data for stack %q is from a newer commit (%s) than installed (%s); enable Restore version to restore it",
			name, short(backupRev), short(installedRev))
	}
	return nil
}

// installedCommit returns the stack's active commit hash and best known
// timestamp for it (commit date from fetched_info if recorded, else built_at,
// approved_at, or fetched_at).
func (s *Service) installedCommit(ctx context.Context, r store.Stack) (string, time.Time) {
	rev := ""
	var ts time.Time
	if g, err := s.generation(ctx, r); err == nil && g != nil && g.Rev != "" {
		rev = g.Rev
		if g.BuiltAt > 0 {
			ts = time.UnixMilli(g.BuiltAt).UTC()
		}
	}
	if rev == "" && r.ApprovedRev != "" {
		rev = r.ApprovedRev
		if r.ApprovedAt > 0 {
			ts = time.UnixMilli(r.ApprovedAt).UTC()
		}
	}
	if rev == "" {
		rev = r.FetchedRev
		if r.FetchedAt > 0 {
			ts = time.UnixMilli(r.FetchedAt).UTC()
		}
	}
	if rev != "" {
		for _, c := range readInfo(r).Commits {
			if c.Rev == rev && c.At > 0 {
				ts = time.Unix(c.At, 0).UTC()
				break
			}
		}
	}
	return rev, ts
}

func (s *Service) defaultCompareCommits(ctx context.Context, r store.Stack, installedRev, backupRev string, backupTakenAt time.Time) (CommitOrder, error) {
	if gh, ok := s.history.(gitHistory); ok {
		if order, decided := gh.compareCommits(ctx, r.Name, r.Source, r.SshKey, installedRev, backupRev); decided {
			return order, nil
		}
	}
	// Fallback when git ancestry and git commit dates cannot be read: compare
	// the backup's timestamp against the installed commit's best known date.
	_, installedAt := s.installedCommit(ctx, r)
	if !backupTakenAt.IsZero() && !installedAt.IsZero() && backupTakenAt.After(installedAt) {
		return CommitNewer, nil
	}
	return CommitSameOrOlder, nil
}

// compareCommits checks whether backupRev is newer than installedRev in the
// stack's git repository: first by git ancestry (merge-base --is-ancestor),
// then by commit timestamps when the commits diverged. Returns decided=false
// when the repository or either commit cannot be read.
func (h gitHistory) compareCommits(ctx context.Context, name, stored, sshKey, installedRev, backupRev string) (CommitOrder, bool) {
	u, ref, local, fetchEnv, err := h.repoSource(stored, sshKey)
	if err != nil {
		return CommitSameOrOlder, false
	}
	repo, as := local, ""
	if local != "" {
		as = h.owner(local)
	} else {
		if h.dir == "" {
			return CommitSameOrOlder, false
		}
		repo = filepath.Join(h.dir, name+".git")
		if _, err := os.Stat(repo); err != nil {
			if err := os.MkdirAll(h.dir, 0o700); err != nil {
				return CommitSameOrOlder, false
			}
			if _, err := h.git(ctx, nil, "init", "-q", "--bare", repo); err != nil {
				return CommitSameOrOlder, false
			}
		}
		if !h.hasCommit(ctx, repo, as, installedRev) || !h.hasCommit(ctx, repo, as, backupRev) {
			// Refresh the bare mirror; best-effort fetch of the default ref and
			// each missing commit directly if the remote allows it.
			_, _ = h.git(ctx, fetchEnv, "-C", repo, "fetch", "-q", "--filter=blob:none", "--no-tags",
				"--", u, "+"+ref+":refs/heads/stack")
			if !h.hasCommit(ctx, repo, as, installedRev) {
				_, _ = h.git(ctx, fetchEnv, "-C", repo, "fetch", "-q", "--filter=blob:none", "--no-tags", "--", u, installedRev)
			}
			if !h.hasCommit(ctx, repo, as, backupRev) {
				_, _ = h.git(ctx, fetchEnv, "-C", repo, "fetch", "-q", "--filter=blob:none", "--no-tags", "--", u, backupRev)
			}
		}
	}
	if !h.hasCommit(ctx, repo, as, installedRev) || !h.hasCommit(ctx, repo, as, backupRev) {
		return CommitSameOrOlder, false
	}

	// 1. Git ancestry: if installedRev is an ancestor of backupRev, backup is newer.
	anc, err := h.isAncestor(ctx, repo, as, installedRev, backupRev)
	if err == nil && anc {
		return CommitNewer, true
	}
	// If backupRev is an ancestor of installedRev, backup is older.
	anc, err = h.isAncestor(ctx, repo, as, backupRev, installedRev)
	if err == nil && anc {
		return CommitSameOrOlder, true
	}

	// 2. Diverged branches (neither is ancestor of the other): compare commit dates.
	installedAt, err1 := h.commitTime(ctx, repo, as, installedRev)
	backupAt, err2 := h.commitTime(ctx, repo, as, backupRev)
	if err1 == nil && err2 == nil {
		if backupAt.After(installedAt) {
			return CommitNewer, true
		}
		return CommitSameOrOlder, true
	}
	return CommitSameOrOlder, false
}

func (h gitHistory) repoSource(stored, sshKey string) (u, ref, local string, env []string, err error) {
	if sshKey != "" && h.keys != nil {
		if src, perr := source.Parse(stored); perr == nil {
			if su, sref, ok := src.SSHRemote(); ok {
				senv, eerr := h.keys.sshEnv(sshKey)
				if eerr != nil {
					return "", "", "", nil, eerr
				}
				return su, sref, "", senv, nil
			}
		}
	}
	u, ref, local, err = remote(stored)
	if err != nil {
		return "", "", "", nil, err
	}
	return u, ref, local, h.auth(u), nil
}

func (h gitHistory) hasCommit(ctx context.Context, repo, asUser, rev string) bool {
	if rev == "" {
		return false
	}
	_, err := h.gitAs(ctx, asUser, nil, "-C", repo, "cat-file", "-e", rev+"^{commit}")
	return err == nil
}

func (h gitHistory) isAncestor(ctx context.Context, repo, asUser, ancestor, descendant string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	res, err := h.r.Run(ctx, cmdrunner.Cmd{
		Module: "stacks", Name: "git",
		Args:       []string{"-C", repo, "merge-base", "--is-ancestor", ancestor, descendant},
		AsUser:     asUser,
		Env:        []string{"GIT_TERMINAL_PROMPT=0"},
		ExpectExit: []int{1},
	})
	if err != nil {
		return false, err
	}
	return res.ExitCode == 0, nil
}

func (h gitHistory) commitTime(ctx context.Context, repo, asUser, rev string) (time.Time, error) {
	out, err := h.gitAs(ctx, asUser, nil, "-C", repo, "show", "-s", "--format=%ct", rev)
	if err != nil {
		return time.Time{}, err
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return time.Time{}, errors.New("unreadable commit timestamp")
	}
	return time.Unix(secs, 0).UTC(), nil
}
