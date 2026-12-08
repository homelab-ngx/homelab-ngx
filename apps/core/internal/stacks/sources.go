package stacks

import (
	"context"
	"path/filepath"

	"homelab-ngx.com/core/internal/source"
)

// SourceCounts is how many stacks on the host have each source's repo,
// waiting ones included. A stored source the host cannot read is not
// counted.
func (s *Service) SourceCounts(ctx context.Context) (source.Counts, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := source.Counts{}
	for _, r := range rows {
		if src, err := source.Parse(r.Source); err == nil {
			out.Add(src)
		}
	}
	return out, nil
}

// draftOf is the draft a stored source is the repo of, or "".
func (s *Service) draftOf(stored string) string {
	return DraftOf(s.host.DraftsDir, stored)
}

// DraftOf is the draft in dir (the drafts folder) that a stored source is
// the repo of, or "".
func DraftOf(dir, stored string) string {
	if dir == "" {
		return ""
	}
	src, err := source.Parse(stored)
	if err != nil {
		return ""
	}
	p := src.LocalPath()
	if p == "" || filepath.Dir(p) != filepath.Clean(dir) {
		return ""
	}
	if name := filepath.Base(p); ValidName(name) {
		return name
	}
	return ""
}
