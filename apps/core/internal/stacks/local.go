package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/source"
)

// A local folder source (git+file://) is the operator's own checkout, owned
// by their user. The daemon never runs git, or nix's git fetcher, as root in
// it: git refuses a repository another user owns, and a repo config such as
// core.fsmonitor would otherwise run as root. Both run as the folder's owner
// instead, and root builds only the store copy that fetch produces.

// fileOwner is the user that owns path, or "" when that is root or unknown.
func fileOwner(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return ""
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10))
	if err != nil {
		return ""
	}
	return u.Username
}

// prefetched is what `nix flake prefetch --json` prints.
type prefetched struct {
	Hash      string `json:"hash"`
	StorePath string `json:"storePath"`
	Locked    struct {
		Type  string `json:"type"`
		Owner string `json:"owner"`
		Repo  string `json:"repo"`
		URL   string `json:"url"`
		Ref   string `json:"ref"`
		Rev   string `json:"rev"`
		Dir   string `json:"dir"`
	} `json:"locked"`
}

// prefetchWithEnv copies ref into the store, as the folder's owner for a local
// source. ownerFn resolves a local path's non-root owner; nil uses fileOwner.
func prefetchWithEnv(ctx context.Context, r cmdrunner.Runner, ref string, env []string, ownerFn func(string) string) (prefetched, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	c := cmdrunner.Cmd{
		Module: "stacks", Name: "nix",
		Args: []string{"--extra-experimental-features", "nix-command flakes",
			"flake", "prefetch", "--json", "--refresh", "--", ref},
		Env: append([]string{"GIT_TERMINAL_PROMPT=0"}, env...),
	}
	if p := source.RefPath(ref); p != "" {
		if ownerFn == nil {
			ownerFn = fileOwner
		}
		c.AsUser = ownerFn(p)
	}
	res, err := r.Run(ctx, c)
	if err != nil {
		return prefetched{}, fmt.Errorf("nix flake prefetch: %w", err)
	}
	var out prefetched
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return prefetched{}, fmt.Errorf("nix flake prefetch: unreadable output: %w", err)
	}
	return out, nil
}

func (s *Service) owner(path string) string {
	if s.ownerOf != nil {
		return s.ownerOf(path)
	}
	return fileOwner(path)
}

func (s *Service) prefetch(ctx context.Context, ref string, extraEnv []string) (prefetched, error) {
	return prefetchWithEnv(ctx, s.r, ref, append(nixEnv(s.host.GitHubTokenFiles), extraEnv...), s.owner)
}

// buildRef is the flake reference the build reads. A local source owned by
// another user is fetched as that user first; root then builds the store
// copy, pinned by its hash.
func (s *Service) buildRef(ctx context.Context, ref string) (string, error) {
	p := source.RefPath(ref)
	if p == "" || s.owner(p) == "" {
		return ref, nil
	}
	f, err := s.prefetch(ctx, ref, nil)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(f.StorePath, "/nix/store/") || f.Hash == "" {
		return "", errors.New("nix flake prefetch: no store path for the local source")
	}
	return storeRef(f.StorePath, f.Hash, source.RefDir(ref)), nil
}

// storeRef is the flake reference of a store copy of a repo, pinned by its
// hash, read in folder dir ("" for its root).
func storeRef(storePath, hash, dir string) string {
	ref := "path:" + storePath + "?narHash=" + url.QueryEscape(hash)
	if dir != "" {
		ref += "&dir=" + url.QueryEscape(dir)
	}
	return ref
}
