package stacks

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/source"
)

// HostSSHKeyName is the name of the host's default deploy key under
// Host.SSHKeysDir.
const HostSSHKeyName = "host"

const knownHostsFileName = "known_hosts"

var sshKeyNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// pinnedForgeHostKeys are the public SSH host keys for the three public forges
// supported with one-click deploy-key links, so the first fetch never stops on
// an interactive prompt or trusts a forged key on the wire.
const pinnedForgeHostKeys = `github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
gitlab.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf
gitlab.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBFSMqzJeV9rUzU4kWitGjeR4PWSa29SPqJ1fVkhtj3Hw9xjLVXVYrU9QlYWrOLXBpQ6KWjbjTDTdDkoohFzgbEY=
gitlab.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQCsj2bNKTBSpIYDEGk9KxsGh3mySTRgMtXL583qmBpzeQ+jqCMRgBqB98u3z++J1sKlXHWfM9dyhSevkMwSbhoR8XIq/U0tCNyokEi/ueaBMCvbcTHhO7FcwzY92WK4Yt0aGROY5qX2UKSeOvuP4D6TPqKF1onrSzH9bx9XUf2lEdWT/ia1NEKjunUqu1xOB/StKDHMoX4/OKyIzuS0q/T1zOATthvasJFoPrAjkohTyaDUz2LN5JoH839hViyEG82yB+MjcFV5MU3N1l1QL3cVUCh93xSaua1N85qivl+siMkPGbO5xR/En4iEY6K2XPASUEMaieWVNTRCtJ4S8H+9
codeberg.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIVIC02vnjFyL+I4RHfvIGNtOgJMe769VTF1VR4EB3ZB
codeberg.org ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBL2pDxWr18SoiDJCGZ5LmxPygTlPu+cCKSkpqkvCyQzl5xmIMeKNdfdBpfbCGDPoZQghePzFZkKJNR/v9Win3Sc=
codeberg.org ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC8hZi7K1/2E2uBX8gwPRJAHvRAob+3Sn+y2hxiEhN0buv1igjYFTgFO2qQD8vLfU/HT/P/rqvEeTvaDfY1y/vcvQ8+YuUYyTwE2UaVU5aJv89y6PEZBYycaJCPdGIfZlLMmjilh/Sk8IWSEK6dQr+g686lu5cSWrFW60ixWpHpEVB26eRWin3lKYWSQGMwwKv4LwmW3ouqqs4Z4vsqRFqXJ/eCi3yhpT+nOjljXvZKiYTpYajqUC48IHAxTWugrKe1vXWOPxVXXMQEPsaIRc2hpK+v1LmfB7GnEGvF1UAKnEZbUuiD9PBEeD5a1MZQIzcoPWCrTxipEpuXQ5Tni4mN
`

type sshKeyInfo struct {
	Name        string
	KeyPath     string
	PublicKey   string
	Fingerprint string
}

// sshKeyStore manages the host's and per-stack Ed25519 SSH keys and a
// pinned known_hosts file in a root-only directory.
type sshKeyStore struct {
	dir string
	mu  sync.Mutex
}

func newSSHKeyStore(dir string) *sshKeyStore {
	if dir == "" {
		return nil
	}
	return &sshKeyStore{dir: dir}
}

func (s *sshKeyStore) ensureHostKey() (sshKeyInfo, error) {
	return s.ensureKey(HostSSHKeyName, "homelab-ngx")
}

func repoKeyName(owner, repo string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(owner + "/" + repo)))
	return "gh-" + hex.EncodeToString(sum[:])[:16]
}

func (s *sshKeyStore) ensureRepoKey(owner, repo string) (sshKeyInfo, error) {
	id := strings.ToLower(owner + "/" + repo)
	return s.ensureKey(repoKeyName(owner, repo), "homelab-ngx:"+id)
}

func (s *sshKeyStore) keyPaths(name string) (priv, pub string, err error) {
	if !sshKeyNameRE.MatchString(name) {
		return "", "", fmt.Errorf("invalid ssh key name %q", name)
	}
	return filepath.Join(s.dir, name), filepath.Join(s.dir, name+".pub"), nil
}

func (s *sshKeyStore) hasKey(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	priv, pub, err := s.keyPaths(name)
	if err != nil {
		return false
	}
	if _, err := os.Stat(priv); err != nil {
		return false
	}
	_, err = os.Stat(pub)
	return err == nil
}

func (s *sshKeyStore) readKey(name string) (sshKeyInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readKeyLocked(name)
}

func (s *sshKeyStore) readKeyLocked(name string) (sshKeyInfo, error) {
	priv, pub, err := s.keyPaths(name)
	if err != nil {
		return sshKeyInfo{}, err
	}
	if _, err := os.Stat(priv); err != nil {
		return sshKeyInfo{}, err
	}
	raw, err := os.ReadFile(pub)
	if err != nil {
		return sshKeyInfo{}, err
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey(raw)
	if err != nil {
		return sshKeyInfo{}, fmt.Errorf("parsing public key %s: %w", pub, err)
	}
	return sshKeyInfo{
		Name:        name,
		KeyPath:     priv,
		PublicKey:   strings.TrimSpace(string(raw)),
		Fingerprint: ssh.FingerprintSHA256(pk),
	}, nil
}

func (s *sshKeyStore) ensureKey(name, comment string) (sshKeyInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if info, err := s.readKeyLocked(name); err == nil {
		return info, nil
	}
	privPath, pubPath, err := s.keyPaths(name)
	if err != nil {
		return sshKeyInfo{}, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return sshKeyInfo{}, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return sshKeyInfo{}, err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return sshKeyInfo{}, err
	}
	privBytes := pem.EncodeToMemory(block)
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return sshKeyInfo{}, err
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	if comment != "" {
		pubLine += " " + comment
	}
	if err := writeAtomic(privPath, privBytes, 0o600); err != nil {
		return sshKeyInfo{}, err
	}
	if err := writeAtomic(pubPath, []byte(pubLine+"\n"), 0o644); err != nil {
		return sshKeyInfo{}, err
	}
	return sshKeyInfo{
		Name:        name,
		KeyPath:     privPath,
		PublicKey:   pubLine,
		Fingerprint: ssh.FingerprintSHA256(sshPub),
	}, nil
}

// ensureKnownHosts guarantees pinned public keys for known forges are present
// without discarding host keys learned earlier for self-hosted servers.
func (s *sshKeyStore) ensureKnownHosts() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, knownHostsFileName)
	existingBytes, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	existing := string(existingBytes)
	have := map[string]bool{}
	for _, line := range strings.Split(existing, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			have[t] = true
		}
	}
	var add []string
	for _, line := range strings.Split(strings.TrimSpace(pinnedForgeHostKeys), "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !have[t] {
			add = append(add, t)
		}
	}
	if len(add) == 0 && len(existingBytes) > 0 {
		return path, nil
	}
	var out bytes.Buffer
	out.Write(bytes.TrimRight(existingBytes, "\n"))
	if out.Len() > 0 {
		out.WriteByte('\n')
	}
	for _, line := range add {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	if err := writeAtomic(path, out.Bytes(), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func (s *sshKeyStore) sshCommand(keyName string) (string, error) {
	info, err := s.readKey(keyName)
	if err != nil {
		return "", err
	}
	kh, err := s.ensureKnownHosts()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(
		"ssh -i %s -o IdentitiesOnly=yes -o BatchMode=yes -o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile=%s -o StrictHostKeyChecking=accept-new",
		shellQuote(info.KeyPath),
		shellQuote(kh),
	), nil
}

func (s *sshKeyStore) sshEnv(keyName string) ([]string, error) {
	cmd, err := s.sshCommand(keyName)
	if err != nil {
		return nil, err
	}
	return []string{"GIT_SSH_COMMAND=" + cmd}, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// isPrivateRepoError reports whether a fetch error looks like missing
// authorization or an invisible private repository rather than a network, DNS,
// or manifest error.
func isPrivateRepoError(err error) bool {
	if err == nil || errors.Is(err, ErrNoManifest) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var p *httpx.Problem
	if errors.As(err, &p) && p.Code == "invalid_manifest" {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, nonAuth := range []string{
		"could not resolve host",
		"couldn't resolve host",
		"name or service not known",
		"temporary failure in name resolution",
		"connection refused",
		"connection timed out",
		"operation timed out",
		"could not connect",
		"network is unreachable",
		"no route to host",
		"host key verification failed",
		"remote host identification has changed",
		"ssl certificate problem",
	} {
		if strings.Contains(msg, nonAuth) {
			return false
		}
	}
	for _, authSignal := range []string{
		"http error 401",
		"http error 403",
		"http error 404",
		"returned error: 401",
		"returned error: 403",
		"returned error: 404",
		"401 unauthorized",
		"403 forbidden",
		"404 not found",
		"permission denied",
		"repository not found",
		"could not read from remote repository",
		"authentication failed",
		"could not read username",
		"terminal prompts disabled",
		"access denied",
	} {
		if strings.Contains(msg, authSignal) {
			return true
		}
	}
	return strings.Contains(msg, "repository ") && strings.Contains(msg, "not found")
}

func (s *Service) sshEnvFor(sshKey string) []string {
	if sshKey == "" || s.sshKeys == nil {
		return nil
	}
	env, err := s.sshKeys.sshEnv(sshKey)
	if err != nil {
		s.log.Warn("stack ssh key unavailable", "key", sshKey, "error", err)
		return nil
	}
	return env
}

func (s *Service) nixEnvFor(sshKey string) []string {
	return append(nixEnv(s.host.GitHubTokenFiles), s.sshEnvFor(sshKey)...)
}

func (s *Service) hostKeyUsedByOtherGitHubRepo(ctx context.Context, src source.Source, excludeStack string) (bool, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.Name == excludeStack || r.SshKey != HostSSHKeyName {
			continue
		}
		other, err := source.Parse(r.Source)
		if err != nil {
			continue
		}
		if _, _, ok := other.GitHubRepo(); ok && !other.Root().Equal(src.Root()) {
			return true, nil
		}
	}
	return false, nil
}

// repoSSHKey is the deploy key another stack of src's repo (any folder or
// branch) reads it with, or "" when none does. excludeStack is left out.
func (s *Service) repoSSHKey(ctx context.Context, src source.Source, excludeStack string) (string, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.Name == excludeStack || r.SshKey == "" {
			continue
		}
		other, err := source.Parse(r.Source)
		if err != nil || !other.Root().Equal(src.Root()) {
			continue
		}
		if r.SshKey == HostSSHKeyName || s.sshKeys.hasKey(r.SshKey) {
			return r.SshKey, nil
		}
	}
	return "", nil
}

func privateRepoProblem(src source.Source, key sshKeyInfo, hostKey bool) *httpx.Problem {
	repo := src.Repo()
	url := src.DeployKeyURL()
	detail := fmt.Sprintf("cannot access private repository %s; add this read-only deploy key (%s) and retry:\n%s",
		repo, key.Fingerprint, key.PublicKey)
	if url != "" {
		detail = fmt.Sprintf("cannot access private repository %s; add this read-only deploy key (%s) at %s and retry:\n%s",
			repo, key.Fingerprint, url, key.PublicKey)
	}
	return httpx.Forbidden("private_repo", "%s", detail).
		With("public_key", key.PublicKey).
		With("fingerprint", key.Fingerprint).
		With("deploy_key_url", url).
		With("host_key", hostKey).
		With("repo", repo)
}

// SSHKeys returns the host's deploy key and any per-stack keys in use for
// private stack repositories.
func (s *Service) SSHKeys(ctx context.Context) (StackSSHKeys, error) {
	if s.sshKeys == nil {
		return StackSSHKeys{}, httpx.Unavailable("ssh_keys_unavailable", "SSH keys are not configured on this host")
	}
	host, err := s.sshKeys.ensureHostKey()
	if err != nil {
		return StackSSHKeys{}, err
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return StackSSHKeys{}, err
	}
	out := StackSSHKeys{
		Host: StackSSHKey{
			PublicKey:   host.PublicKey,
			Fingerprint: host.Fingerprint,
		},
		Stacks: []StackSSHKey{},
	}
	for _, r := range rows {
		if r.SshKey == "" || r.SshKey == HostSSHKeyName {
			continue
		}
		k, err := s.sshKeys.readKey(r.SshKey)
		if err != nil {
			s.log.Warn("stack ssh key not readable", "stack", r.Name, "key", r.SshKey, "error", err)
			continue
		}
		out.Stacks = append(out.Stacks, StackSSHKey{
			PublicKey:   k.PublicKey,
			Fingerprint: k.Fingerprint,
			Stack:       r.Name,
			Repo:        repoOf(r.Source),
		})
	}
	return out, nil
}

// ExportedSSHKey is one deploy key pair exported in plain text for a restic
// server snapshot.
type ExportedSSHKey struct {
	Name       string
	PrivateKey string
	PublicKey  string
}

// ExportedSSHKeys holds every deploy key pair and the known_hosts file from
// the host's SSH keys directory.
type ExportedSSHKeys struct {
	Keys       []ExportedSSHKey
	KnownHosts string
}

// ExportSSHKeys reads all stack SSH deploy keys (private and public) and
// known_hosts in plain text for the server snapshot.
func (s *Service) ExportSSHKeys(_ context.Context) (ExportedSSHKeys, error) {
	out := ExportedSSHKeys{Keys: []ExportedSSHKey{}}
	if s.sshKeys == nil {
		return out, nil
	}
	s.sshKeys.mu.Lock()
	defer s.sshKeys.mu.Unlock()
	ents, err := os.ReadDir(s.sshKeys.dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("read ssh keys directory: %w", err)
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == knownHostsFileName {
			b, err := os.ReadFile(filepath.Join(s.sshKeys.dir, name))
			if err != nil {
				return out, fmt.Errorf("read %s: %w", knownHostsFileName, err)
			}
			out.KnownHosts = string(b)
			continue
		}
		if !sshKeyNameRE.MatchString(name) {
			continue
		}
		priv, err := os.ReadFile(filepath.Join(s.sshKeys.dir, name))
		if err != nil {
			return out, fmt.Errorf("read ssh key %q: %w", name, err)
		}
		pub, err := os.ReadFile(filepath.Join(s.sshKeys.dir, name+".pub"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, fmt.Errorf("read ssh public key %q: %w", name, err)
		}
		out.Keys = append(out.Keys, ExportedSSHKey{
			Name:       name,
			PrivateKey: string(priv),
			PublicKey:  strings.TrimSpace(string(pub)),
		})
	}
	slices.SortFunc(out.Keys, func(a, b ExportedSSHKey) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// ImportSSHKeys writes in's deploy key pairs into the host's SSH keys
// directory, replacing a key of the same name, and adds in's known_hosts
// lines to the file. Keys not in in stay: one may be in use by a stack
// installed here. A server snapshot's restore uses it, so a private-repo
// stack installs with the key its forge already trusts.
func (s *Service) ImportSSHKeys(_ context.Context, in ExportedSSHKeys) error {
	if s.sshKeys == nil {
		return errors.New("this host keeps no ssh keys")
	}
	for _, k := range in.Keys {
		if !sshKeyNameRE.MatchString(k.Name) || k.Name == knownHostsFileName {
			return fmt.Errorf("invalid ssh key name %q", k.Name)
		}
		if _, err := ssh.ParseRawPrivateKey([]byte(k.PrivateKey)); err != nil {
			return fmt.Errorf("ssh key %q: %w", k.Name, err)
		}
	}
	st := s.sshKeys
	st.mu.Lock()
	err := func() error {
		if err := os.MkdirAll(st.dir, 0o700); err != nil {
			return err
		}
		for _, k := range in.Keys {
			priv, pub, _ := st.keyPaths(k.Name)
			if err := writeAtomic(priv, []byte(strings.TrimRight(k.PrivateKey, "\n")+"\n"), 0o600); err != nil {
				return err
			}
			pubLine := strings.TrimSpace(k.PublicKey)
			if pubLine == "" {
				signer, err := ssh.ParsePrivateKey([]byte(k.PrivateKey))
				if err != nil {
					return fmt.Errorf("ssh key %q: %w", k.Name, err)
				}
				pubLine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
			}
			if err := writeAtomic(pub, []byte(pubLine+"\n"), 0o644); err != nil {
				return err
			}
		}
		if strings.TrimSpace(in.KnownHosts) == "" {
			return nil
		}
		path := filepath.Join(st.dir, knownHostsFileName)
		existing, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		have := map[string]bool{}
		var out bytes.Buffer
		for _, line := range strings.Split(string(existing)+"\n"+in.KnownHosts, "\n") {
			t := strings.TrimSpace(line)
			if t == "" || have[t] {
				continue
			}
			have[t] = true
			out.WriteString(t)
			out.WriteByte('\n')
		}
		return writeAtomic(path, out.Bytes(), 0o644)
	}()
	st.mu.Unlock()
	if err != nil {
		return err
	}
	_, err = st.ensureKnownHosts()
	return err
}

// repoOf is a stored source's repo for a message, or the source as it is
// when the host cannot read it.
func repoOf(stored string) string {
	if src, err := source.Parse(stored); err == nil {
		return src.Repo()
	}
	return stored
}
