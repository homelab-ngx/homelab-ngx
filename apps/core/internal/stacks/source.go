package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/source"
)

// Fetched is one commit of a stack's source.
type Fetched struct {
	// Rev is the commit hash.
	Rev string
	// URL is the locked flake reference of that commit.
	URL string
	// Manifest is the raw homelab-stack.json of that commit.
	Manifest []byte
	// StorePath is the commit's tree in the store, the whole repo; empty
	// in tests.
	StorePath string
	// Dir is the folder of the repo the stack is in (the source's dir);
	// "" is the repo's root. The manifest and flake.nix are read there.
	Dir string
	// NoFlake means the commit has no flake.nix in the stack's folder.
	NoFlake bool
	// MinVersion is the manifest's minimum version, from manifest
	// validation; the host stores it with the manifest.
	MinVersion string
}

// ErrNoManifest means the source has no homelab-stack.json (in its folder).
var ErrNoManifest = errors.New("the repo has no " + ManifestFile)

// ErrFileInvalid means a file read from a fetched repo is not a regular file
// (such as a symbolic link or directory) or exceeds the size limit.
var ErrFileInvalid = errors.New("invalid file in repo")

// MaxManifestSize bounds a stack's homelab-stack.json in bytes (1 MiB).
const MaxManifestSize = 1 << 20

// fetchTimeout bounds one fetch; a stack repo is small.
const fetchTimeout = 2 * time.Minute

// NixSource fetches a stack's source with the host's nix.
type NixSource struct {
	r          cmdrunner.Runner
	tokenFiles []string
	ownerOf    func(string) string
	// readFile is readSafeFile; a seam for tests, which have no store path.
	readFile func(root, rel string, maxBytes int64) ([]byte, error)
}

// NewNixSource returns the fetcher. tokenFiles are where a GitHub access token
// for private repos may live; the first non-empty file wins.
func NewNixSource(r cmdrunner.Runner, tokenFiles ...string) *NixSource {
	return &NixSource{r: r, tokenFiles: slices.Clone(tokenFiles), readFile: readSafeFile}
}

// Fetch resolves source to its newest commit, copies that commit into the
// store and reads the manifest from it. Nothing from the repo is evaluated.
func (n *NixSource) Fetch(ctx context.Context, source string) (Fetched, error) {
	return n.FetchWithEnv(ctx, source, nixEnv(n.tokenFiles))
}

// FetchWithEnv resolves source to its newest commit using extra environment
// variables (such as GIT_SSH_COMMAND for a private repository).
func (n *NixSource) FetchWithEnv(ctx context.Context, src string, env []string) (Fetched, error) {
	out, url, err := n.prefetchLocked(ctx, src, env)
	if err != nil {
		return Fetched{}, err
	}
	dir := source.RefDir(url)
	data, err := n.readFile(out.StorePath, path.Join(dir, ManifestFile), MaxManifestSize)
	if errors.Is(err, fs.ErrNotExist) {
		if dir != "" {
			return Fetched{}, fmt.Errorf("%w in %s", ErrNoManifest, dir)
		}
		return Fetched{}, ErrNoManifest
	}
	if err != nil {
		return Fetched{}, err
	}
	_, err = n.readFile(out.StorePath, path.Join(dir, FlakeFile), MaxManifestSize)
	noFlake := errors.Is(err, fs.ErrNotExist)
	if err != nil && !noFlake {
		return Fetched{}, err
	}
	return Fetched{Rev: out.Locked.Rev, URL: url, Manifest: data, StorePath: out.StorePath, Dir: dir, NoFlake: noFlake}, nil
}

func (n *NixSource) prefetchLocked(ctx context.Context, ref string, env []string) (prefetched, string, error) {
	out, err := prefetchWithEnv(ctx, n.r, source.Committed(ref), env, n.ownerOf)
	if err != nil {
		return prefetched{}, "", err
	}
	l := out.Locked
	if l.Rev == "" || !strings.HasPrefix(out.StorePath, "/nix/store/") {
		return prefetched{}, "", errors.New("nix flake prefetch: the source did not resolve to a commit")
	}
	// The folder is taken from the reference asked for; nix's locked dir
	// is used only when that has none.
	dir := source.RefDir(ref)
	if dir == "" {
		dir = l.Dir
	}
	url, err := source.Locked(l.Type, l.Owner, l.Repo, l.URL, l.Ref, l.Rev, dir)
	if err != nil {
		return prefetched{}, "", fmt.Errorf("nix flake prefetch: %w", err)
	}
	return out, url, nil
}

// readSafeFile reads rel under root, refusing symbolic links at any path
// component, non-regular files and files larger than maxBytes.
func readSafeFile(root, rel string, maxBytes int64) ([]byte, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || path.Clean(rel) != rel ||
		rel == ".." || strings.HasPrefix(rel, "../") || strings.ContainsAny(rel, "\\\x00") {
		return nil, fmt.Errorf("%w: %q is not a plain path in the repo", ErrFileInvalid, rel)
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("%w: negative size limit", ErrFileInvalid)
	}
	fi, err := lstatNoLinks(root, rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if errors.Is(err, errNotPlain) {
			return nil, fmt.Errorf("%w: %v", ErrFileInvalid, err)
		}
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrFileInvalid, rel)
	}
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrFileInvalid, rel, maxBytes)
	}
	f, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sfi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !sfi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrFileInvalid, rel)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrFileInvalid, rel, maxBytes)
	}
	return data, nil
}
