package stacks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/source"
)

// placeholderID is the uid or gid a stack's user or group takes in a build
// outside an install, when its folder is not on this machine or root owns
// it: the build only has to work, an install uses the real ids.
const placeholderID = 65000

// PlaceholderPaths are the host folders a build outside an install gives a
// stack's path variables: each one's default, else "" (a placeholder).
func PlaceholderPaths(m Manifest) map[string]string {
	paths := map[string]string{}
	for _, v := range m.pathVars() {
		paths[v.Name] = ""
		if v.Default != nil {
			paths[v.Name] = *v.Default
		}
	}
	return paths
}

// PlaceholderOwner reads who owns a folder for a build outside an install:
// the folder's owner when it exists and is not root, else placeholderID.
func PlaceholderOwner(path string) (uid, gid uint32, err error) {
	uid, gid = placeholderID, placeholderID
	if path == "" {
		return uid, gid, nil
	}
	if u, g, err := statOwner(path); err == nil {
		if u != 0 {
			uid = u
		}
		if g != 0 {
			gid = g
		}
	}
	return uid, gid, nil
}

// FileBuild builds a stack's files outside an install, the way an install
// builds them: `homelab stacks build` and a draft's Build. Nothing is
// installed or started.
type FileBuild struct {
	// Runner runs nix and git.
	Runner cmdrunner.Runner
	// Ref is the flake reference of the files: a path:, git+file:// or
	// remote reference. It is copied into the store first.
	Ref string
	// Name is the stack name to build for (its hostname); "" is the
	// manifest's.
	Name string
	// Nixpkgs is a channel or commit; "" is the manifest's.
	Nixpkgs string
	// GPU is the host's graphics stack, used with the GPU grant.
	GPU GPU
	// TimeZone is the host's; "" leaves NixOS's default.
	TimeZone string
	// Domain is the host's private domain for resolving route labels; "" leaves
	// them as labels.
	Domain string
	// GitHubTokenFiles are where a GitHub access token for private repos may live.
	GitHubTokenFiles []string
	// Gate coordinates builds with Nix store garbage collection; nil does not
	// coordinate with a daemon collector.
	Gate *StoreGate
	// OnLine gets each command before it runs and every line nix prints
	// while it builds; nil drops them.
	OnLine func(string)
	// OnStart, when set, is told what is about to be built.
	OnStart func(name, nixpkgs, rev string)
}

// Run copies the files into the store, reads their manifest, writes the
// daemon's wrapper flake and builds it. It returns the system's store path.
func (b FileBuild) Run(ctx context.Context) (string, error) {
	// No collection of the store's garbage while the copy of the files and
	// the build are all that name their paths.
	if b.Gate != nil {
		defer b.Gate.hold()()
	}
	if b.OnLine != nil {
		ctx = withCommandLog(ctx, b.OnLine)
	}
	env := nixEnv(b.GitHubTokenFiles)
	f, err := prefetchWithEnv(ctx, b.Runner, b.Ref, env, nil)
	if err != nil {
		return "", fmt.Errorf("copying the files: %w", err)
	}
	if !strings.HasPrefix(f.StorePath, "/nix/store/") || f.Hash == "" {
		return "", errors.New("copying the files: nix gave no store path")
	}
	// A stack in a folder of its repo is read there; the whole repo is in
	// the store, so its flake may use files outside the folder.
	stackDir := source.RefDir(b.Ref)
	if stackDir == "" {
		stackDir = f.Locked.Dir
	}
	raw, err := os.ReadFile(filepath.Join(f.StorePath, stackDir, ManifestFile))
	if err != nil {
		return "", fmt.Errorf("%s: %w", ManifestFile, err)
	}
	if _, err := os.Stat(filepath.Join(f.StorePath, stackDir, FlakeFile)); err != nil {
		return "", fmt.Errorf("%s: %w", FlakeFile, err)
	}
	name := b.Name
	vm, err := ValidateManifest(raw, ManifestHost{Domain: b.Domain, NeedDomain: true, StorePath: f.StorePath, Dir: stackDir, Name: name})
	if err != nil {
		return "", fmt.Errorf("%s: %w", ManifestFile, err)
	}
	m := vm.Manifest
	if len(vm.Unknown) > 0 && b.OnLine != nil {
		b.OnLine(fmt.Sprintf("Warning: %s: %s (ignored)", ManifestFile, (&UnknownFieldsError{Fields: vm.Unknown}).Error()))
	}
	if b.OnLine != nil {
		for _, w := range RouteHostWarnings(raw) {
			b.OnLine(fmt.Sprintf("Warning: %s: %s", ManifestFile, w))
		}
	}
	if name == "" {
		name = m.Name
	}
	spec := b.Nixpkgs
	if spec == "" {
		spec = m.Nixpkgs
	}
	rev, err := ResolveNixpkgs(ctx, b.Runner, spec)
	if err != nil {
		return "", err
	}
	host, _, err := BuildHostModule(m, PlaceholderPaths(m), PlaceholderOwner, b.GPU)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "homelab-stack-build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	w := Wrapper{
		Name: name, NixpkgsRev: rev, TimeZone: b.TimeZone, Host: host,
		Ref: storeRef(f.StorePath, f.Hash, stackDir),
	}
	if b.OnStart != nil {
		b.OnStart(name, spec, rev)
	}
	if err := w.Write(ctx, b.Runner, dir, env); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	// Without the structured log, iets holds a build's output until it ends
	// and prints a failed one with no error message.
	c := ietsBuild("path:"+dir+"#"+WrapperSystem, "--no-link", "--print-out-paths", "--print-build-logs", "--log-format", "internal-json")
	c.Env = env
	c.DropStderr = true
	log := &nixLog{}
	c.OnLine = func(stream, line string) {
		if b.OnLine == nil || stream == "stdout" {
			return
		}
		ev, ok := parseNixEvent(line)
		if !ok {
			b.OnLine(line)
			return
		}
		for _, l := range log.apply(ev, time.Now()) {
			b.OnLine(l)
		}
	}
	res, err := runIets(ctx, b.Runner, c)
	if err != nil {
		// nix's error is in the lines OnLine was given; the command's own
		// error repeats all of it.
		var ce *cmdrunner.Error
		if errors.As(err, &ce) && ce.Result.ExitCode > 0 {
			return "", fmt.Errorf("nix build failed (exit %d)", ce.Result.ExitCode)
		}
		return "", fmt.Errorf("nix build: %w", err)
	}
	system, err := buildPath(res.Stdout)
	if err != nil {
		return "", err
	}
	if err := CheckBackupUnits(system, m); err != nil {
		return "", err
	}
	return system, nil
}
