package routes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// DomainImportGlob returns the Caddyfile import glob for a domain's route files
// inside dir. Underscore cannot appear in a DNS name, so no two domains can
// match each other's glob, and Caddy accepts a glob that matches zero files.
func DomainImportGlob(dir, domain string) string {
	return filepath.Join(dir, fmt.Sprintf("domain_%s_*.caddy", normalizeDomain(domain)))
}

// domainRouteFilename is the single route file written per domain with active routes.
func domainRouteFilename(domain string) string {
	return fmt.Sprintf("domain_%s_routes.caddy", normalizeDomain(domain))
}

type renderedRoute struct {
	ID      int64
	Label   string
	Domain  string
	Addr    string
	Port    int
	MaxBody string
}

// renderDomainSnippet builds the Caddyfile route blocks for one domain.
// Every field is validated again here so unvalidated text can never reach Caddy.
func renderDomainSnippet(items []renderedRoute) (string, error) {
	sorted := slices.Clone(items)
	slices.SortFunc(sorted, func(a, b renderedRoute) int {
		if c := strings.Compare(a.Label, b.Label); c != 0 {
			return c
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	var b strings.Builder
	for _, r := range sorted {
		label := normalizeLabel(r.Label)
		domain := normalizeDomain(r.Domain)
		if !labelRE.MatchString(label) || !domainRE.MatchString(domain) {
			return "", fmt.Errorf("route %d has an invalid host %q.%q", r.ID, r.Label, r.Domain)
		}
		addr, err := netip.ParseAddr(strings.TrimSpace(r.Addr))
		if err != nil || !addr.Is4() {
			return "", fmt.Errorf("route %d has an invalid upstream address %q", r.ID, r.Addr)
		}
		if r.Port < 1 || r.Port > 65535 {
			return "", fmt.Errorf("route %d has an invalid port %d", r.ID, r.Port)
		}
		maxBody := strings.TrimSpace(r.MaxBody)
		if maxBody != "" && !maxBodyRE.MatchString(maxBody) {
			return "", fmt.Errorf("route %d has an invalid max_body %q", r.ID, r.MaxBody)
		}
		m := fmt.Sprintf("@route_%d", r.ID)
		fmt.Fprintf(&b, "%s host %s.%s\nhandle %s {\n", m, label, domain, m)
		if maxBody != "" {
			fmt.Fprintf(&b, "\trequest_body {\n\t\tmax_size %s\n\t}\n", maxBody)
		}
		fmt.Fprintf(&b, "\treverse_proxy %s:%d\n}\n", addr.String(), r.Port)
	}
	return b.String(), nil
}

// renderAllFiles renders per-domain route files keyed by base filename for all
// routes whose domain is configured and whose stack is running with an address.
func renderAllFiles(rows []renderedRoute, configuredDomains []string) (map[string]string, error) {
	allowed := map[string]bool{}
	for _, d := range configuredDomains {
		if n := normalizeDomain(d); n != "" {
			allowed[n] = true
		}
	}
	byDomain := map[string][]renderedRoute{}
	for _, r := range rows {
		d := normalizeDomain(r.Domain)
		if d == "" || !allowed[d] || r.Addr == "" {
			continue
		}
		byDomain[d] = append(byDomain[d], r)
	}
	out := make(map[string]string, len(byDomain))
	for d, list := range byDomain {
		snippet, err := renderDomainSnippet(list)
		if err != nil {
			return nil, err
		}
		if snippet != "" {
			out[domainRouteFilename(d)] = snippet
		}
	}
	return out, nil
}

func readCaddyDir(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".caddy") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out[e.Name()] = string(b)
	}
	return out, nil
}

func equalFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func applyFiles(dir string, prev, want map[string]string, keepLegacy bool) error {
	for name, content := range want {
		if old, ok := prev[name]; ok && old == content {
			continue
		}
		if err := writeFile(filepath.Join(dir, name), content, 0o644); err != nil {
			return err
		}
	}
	for name := range prev {
		if _, ok := want[name]; ok {
			continue
		}
		if keepLegacy && !strings.HasPrefix(name, "domain_") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func restoreFiles(dir string, prev, written map[string]string) {
	for name := range written {
		if _, existed := prev[name]; !existed {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	for name, content := range prev {
		_ = writeFile(filepath.Join(dir, name), content, 0o644)
	}
}

func (s *Service) reloadCaddy(ctx context.Context) error {
	if s.runner == nil {
		return nil
	}
	_, err := s.runner.Run(ctx, cmdrunner.Cmd{
		Module: "routes",
		Name:   "systemctl",
		Args:   []string{"reload", "caddy.service"},
	})
	return err
}

// writeFile replaces path atomically with exactly mode so the daemon's umask
// never hides route files from Caddy.
func writeFile(path, content string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
