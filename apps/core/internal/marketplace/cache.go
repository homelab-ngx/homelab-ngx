package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"

	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
)

// fetchParallel is how many stacks a refresh reads at a time.
const fetchParallel = 4

// listingRules names the rules a cached listing was made by. A cached
// stack is read again, at an unchanged commit too, when the host reads a
// newer manifest version or this changes.
var listingRules = stacks.HostManifestVersion() + "/1"

// cache is what a marketplace row keeps of its last good refresh: the
// index's commit, and each listed stack as last read.
type cache struct {
	Commit string        `json:"commit"`
	Rules  string        `json:"rules"`
	Stacks []cachedStack `json:"stacks"`
}

// cachedStack is one listed stack as last read. Commit is the commit its
// listing or its problem was read at; a stack whose commit has not moved
// is not fetched again. A failed fetch keeps the last listing and commit.
type cachedStack struct {
	Source        string          `json:"source"`
	Featured      bool            `json:"featured,omitempty"`
	Commit        string          `json:"commit,omitempty"`
	Listing       *stacks.Listing `json:"listing,omitempty"`
	Problem       StackProblem    `json:"problem,omitempty"`
	ProblemDetail string          `json:"problem_detail,omitempty"`
}

// decodeCache reads a row's cache; one written in another form (such as an
// older host's index) reads as empty.
func decodeCache(raw string) cache {
	var c cache
	if raw == "" || json.Unmarshal([]byte(raw), &c) != nil || c.Rules == "" {
		return cache{}
	}
	return c
}

// readStacks reads every stack idx lists, fetchParallel at a time. A stack
// whose commit is unchanged since old was made by the same rules is kept as
// it was, without a fetch.
func (s *Service) readStacks(ctx context.Context, idx Index, old cache) []cachedStack {
	prev := map[string]cachedStack{}
	if old.Rules == listingRules {
		for _, c := range old.Stacks {
			if src, err := source.ParseStored(c.Source); err == nil {
				prev[src.Key()+"\x00"+src.Branch()] = c
			}
		}
	}
	out := make([]cachedStack, len(idx.Stacks))
	sem := make(chan struct{}, fetchParallel)
	var wg sync.WaitGroup
	for i, e := range idx.Stacks {
		src, err := source.ParseStored(e.Source)
		if err != nil {
			out[i] = cachedStack{Source: e.Source, Featured: e.Featured, Problem: ProblemFetchFailed, ProblemDetail: err.Error()}
			continue
		}
		last := prev[src.Key()+"\x00"+src.Branch()]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
			}
			c := s.readStack(ctx, src, last)
			c.Source, c.Featured = e.Source, e.Featured
			out[i] = c
		}()
	}
	wg.Wait()
	return out
}

// readStack reads one stack's manifest, in its folder of its repo, at the
// repo's newest commit, and lists it.
func (s *Service) readStack(ctx context.Context, src source.Source, last cachedStack) cachedStack {
	failed := func(err error) cachedStack {
		last.Problem, last.ProblemDetail = ProblemFetchFailed, err.Error()
		if last.Listing == nil {
			last.Commit = ""
		}
		return last
	}
	if err := ctx.Err(); err != nil {
		return failed(err)
	}
	if last.Commit != "" && last.Problem != ProblemFetchFailed {
		head, err := s.files.Head(ctx, src)
		if err != nil {
			return failed(err)
		}
		if head == last.Commit {
			return last
		}
	}
	commit, data, err := s.files.File(ctx, src, path.Join(src.Dir(), stacks.ManifestFile), stacks.MaxManifestSize)
	switch {
	case errors.Is(err, fs.ErrNotExist) && src.Dir() != "":
		return cachedStack{Commit: commit, Problem: ProblemNoManifest, ProblemDetail: "folder " + src.Dir() + " of the repo has no " + stacks.ManifestFile}
	case errors.Is(err, fs.ErrNotExist):
		return cachedStack{Commit: commit, Problem: ProblemNoManifest, ProblemDetail: "the repo has no " + stacks.ManifestFile}
	case errors.Is(err, stacks.ErrFileInvalid):
		return cachedStack{Commit: commit, Problem: ProblemInvalidManifest, ProblemDetail: err.Error()}
	case err != nil:
		return failed(err)
	}
	l, err := stacks.ListManifest(data)
	var tooNew *stacks.ManifestTooNewError
	switch {
	case errors.As(err, &tooNew):
		return cachedStack{Commit: commit, Problem: ProblemManifestTooNew, ProblemDetail: err.Error()}
	case err != nil:
		return cachedStack{Commit: commit, Problem: ProblemInvalidManifest, ProblemDetail: err.Error()}
	}
	return cachedStack{Commit: commit, Listing: &l}
}

// iconURLPrefix starts the icon name of an https icon. A slug has no dot,
// so the two never meet.
const iconURLPrefix = "url."

// iconName is the name a search result gives icon: the slug, or for an
// https URL its prefixed hash, which the daemon serves by fetching it.
func iconName(icon string) string {
	if !strings.HasPrefix(icon, "https://") {
		return icon
	}
	sum := sha256.Sum256([]byte(icon))
	return iconURLPrefix + hex.EncodeToString(sum[:])
}

// iconURL finds the https icon a cached listing names by its icon name.
func iconURL(caches []cache, name string) (string, bool) {
	for _, c := range caches {
		for _, st := range c.Stacks {
			if st.Listing == nil {
				continue
			}
			urls := []string{st.Listing.Icon}
			for _, a := range st.Listing.Apps {
				urls = append(urls, a.Icon)
			}
			for _, u := range urls {
				if strings.HasPrefix(u, "https://") && iconName(u) == name {
					return u, true
				}
			}
		}
	}
	return "", false
}

func (c cachedStack) String() string { return fmt.Sprintf("%s@%s", c.Source, c.Commit) }
