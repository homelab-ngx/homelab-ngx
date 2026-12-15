package routes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	ID            int64
	Label         string
	Domain        string
	Addr          string
	Port          int
	MaxBody       string
	RequireSignin bool
	SigninBypass  string
}

func validateBypassRegex(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if strings.ContainsAny(p, "\"`\r\n\x00") {
		return "", fmt.Errorf("invalid bypass regex %q", raw)
	}
	if _, err := regexp.Compile(p); err != nil {
		return "", fmt.Errorf("invalid bypass regex %q: %w", raw, err)
	}
	return p, nil
}

func validateGateAddr(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", fmt.Errorf("invalid sign-in gate address %q", raw)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return "", fmt.Errorf("sign-in gate address %q must be loopback", raw)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("invalid sign-in gate port %q", portStr)
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

func writeForwardAuth(b *strings.Builder, indent string, id int64, gateHost, gateAddr string) {
	fmt.Fprintf(b, "%sreverse_proxy %s {\n", indent, gateAddr)
	fmt.Fprintf(b, "%s\tmethod GET\n", indent)
	fmt.Fprintf(b, "%s\trewrite /oauth2/auth\n", indent)
	fmt.Fprintf(b, "%s\theader_up X-Forwarded-Method {method}\n", indent)
	fmt.Fprintf(b, "%s\theader_up X-Forwarded-Uri {uri}\n", indent)
	fmt.Fprintf(b, "%s\t@good_%d status 2xx\n", indent, id)
	fmt.Fprintf(b, "%s\thandle_response @good_%d {\n", indent, id)
	fmt.Fprintf(b, "%s\t\tcopy_response_headers {\n", indent)
	fmt.Fprintf(b, "%s\t\t\tinclude Set-Cookie\n", indent)
	fmt.Fprintf(b, "%s\t\t}\n", indent)
	fmt.Fprintf(b, "%s\t\t@has_user_%d not vars {rp.header.X-Auth-Request-User} \"\"\n", indent, id)
	fmt.Fprintf(b, "%s\t\trequest_header @has_user_%d X-Forwarded-User {rp.header.X-Auth-Request-User}\n", indent, id)
	fmt.Fprintf(b, "%s\t\t@has_email_%d not vars {rp.header.X-Auth-Request-Email} \"\"\n", indent, id)
	fmt.Fprintf(b, "%s\t\trequest_header @has_email_%d X-Forwarded-Email {rp.header.X-Auth-Request-Email}\n", indent, id)
	fmt.Fprintf(b, "%s\t\t@has_groups_%d not vars {rp.header.X-Auth-Request-Groups} \"\"\n", indent, id)
	fmt.Fprintf(b, "%s\t\trequest_header @has_groups_%d X-Forwarded-Groups {rp.header.X-Auth-Request-Groups}\n", indent, id)
	fmt.Fprintf(b, "%s\t}\n", indent)
	fmt.Fprintf(b, "%s\t@unauth_%d status 401\n", indent, id)
	fmt.Fprintf(b, "%s\thandle_response @unauth_%d {\n", indent, id)
	fmt.Fprintf(b, "%s\t\tredir https://%s/oauth2/start?rd=https://{host}{http.request.uri_escaped} 302\n", indent, gateHost)
	fmt.Fprintf(b, "%s\t}\n", indent)
	fmt.Fprintf(b, "%s}\n", indent)
}

// renderDomainSnippet builds the Caddyfile route blocks for one domain.
// Every field is validated again here so unvalidated text can never reach Caddy.
func renderDomainSnippet(domain string, items []renderedRoute, hasSignin bool, gateLabel, gateAddr string) (string, error) {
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
	d := normalizeDomain(domain)
	if d == "" && len(sorted) > 0 {
		d = normalizeDomain(sorted[0].Domain)
	}
	needsGate := hasSignin
	for _, r := range sorted {
		if r.RequireSignin {
			needsGate = true
			break
		}
	}
	var validGateHost, validGateAddr string
	if needsGate {
		gl := normalizeLabel(gateLabel)
		if gl == "" {
			gl = DefaultSigninLabel
		}
		if !labelRE.MatchString(gl) || !domainRE.MatchString(d) {
			return "", fmt.Errorf("invalid sign-in gate host %q.%q", gateLabel, domain)
		}
		if gateAddr == "" {
			gateAddr = DefaultSigninGateAddr
		}
		var err error
		validGateAddr, err = validateGateAddr(gateAddr)
		if err != nil {
			return "", err
		}
		validGateHost = gl + "." + d
	}

	var b strings.Builder
	if needsGate {
		fmt.Fprintf(&b, "@signin host %s\nhandle @signin {\n\treverse_proxy %s\n}\n", validGateHost, validGateAddr)
	}
	for _, r := range sorted {
		label := normalizeLabel(r.Label)
		dom := normalizeDomain(r.Domain)
		if !labelRE.MatchString(label) || !domainRE.MatchString(dom) {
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
		if !r.RequireSignin {
			fmt.Fprintf(&b, "%s host %s.%s\nhandle %s {\n", m, label, dom, m)
			if maxBody != "" {
				fmt.Fprintf(&b, "\trequest_body {\n\t\tmax_size %s\n\t}\n", maxBody)
			}
			fmt.Fprintf(&b, "\treverse_proxy %s:%d\n}\n", addr.String(), r.Port)
			continue
		}
		bypass, err := validateBypassRegex(r.SigninBypass)
		if err != nil {
			return "", fmt.Errorf("route %d: %w", r.ID, err)
		}
		fmt.Fprintf(&b, "%s host %s.%s\nhandle %s {\n\troute {\n", m, label, dom, m)
		b.WriteString("\t\trequest_header -X-Forwarded-User\n")
		b.WriteString("\t\trequest_header -X-Forwarded-Email\n")
		b.WriteString("\t\trequest_header -X-Forwarded-Groups\n")
		if maxBody != "" {
			fmt.Fprintf(&b, "\t\trequest_body {\n\t\t\tmax_size %s\n\t\t}\n", maxBody)
		}
		if bypass != "" {
			fmt.Fprintf(&b, "\t\t@bypass_%d path_regexp `%s`\n", r.ID, bypass)
			fmt.Fprintf(&b, "\t\thandle @bypass_%d {\n", r.ID)
			fmt.Fprintf(&b, "\t\t\treverse_proxy %s:%d\n", addr.String(), r.Port)
			b.WriteString("\t\t}\n\t\thandle {\n")
			writeForwardAuth(&b, "\t\t\t", r.ID, validGateHost, validGateAddr)
			fmt.Fprintf(&b, "\t\t\treverse_proxy %s:%d\n", addr.String(), r.Port)
			b.WriteString("\t\t}\n")
		} else {
			writeForwardAuth(&b, "\t\t", r.ID, validGateHost, validGateAddr)
			fmt.Fprintf(&b, "\t\treverse_proxy %s:%d\n", addr.String(), r.Port)
		}
		b.WriteString("\t}\n}\n")
	}
	return b.String(), nil
}

// renderAllFiles renders per-domain route files keyed by base filename for all
// routes whose domain is configured and whose stack is running with an address,
// plus a sign-in gate handler for every configured domain with sign-in routes.
func renderAllFiles(rows []renderedRoute, configuredDomains []string, signinDomains map[string]bool, gateLabel, gateAddr string) (map[string]string, error) {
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
	domains := map[string]bool{}
	for d := range byDomain {
		domains[d] = true
	}
	for d, on := range signinDomains {
		n := normalizeDomain(d)
		if on && allowed[n] {
			domains[n] = true
		}
	}
	out := make(map[string]string, len(domains))
	for d := range domains {
		snippet, err := renderDomainSnippet(d, byDomain[d], signinDomains[d], gateLabel, gateAddr)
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
