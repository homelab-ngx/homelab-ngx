package routes

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

type unmigratedTunnelRoute struct {
	Hostname string
	Target   string
}

func resolveLegacyTarget(target, primary string) string {
	t := normalizeDomain(target)
	if t == "" || strings.Contains(t, ".") || primary == "" {
		return t
	}
	return t + "." + primary
}

func isDashboardHost(host, dashboardHost, primary string) bool {
	if dashboardHost == "" {
		return false
	}
	h := resolveLegacyTarget(host, primary)
	return h != "" && strings.EqualFold(h, dashboardHost)
}

// mergeTunnelPaths combines path regexes for legacy tunnel routes that shared
// one hostname. An empty path matches every path and therefore wins over any
// restricted path.
func mergeTunnelPaths(paths []string) string {
	var uniq []string
	seen := map[string]bool{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			return ""
		}
		if !seen[p] {
			seen[p] = true
			uniq = append(uniq, p)
		}
	}
	if len(uniq) == 0 {
		return ""
	}
	if len(uniq) == 1 {
		return uniq[0]
	}
	parts := make([]string, len(uniq))
	for i, p := range uniq {
		parts[i] = "(?:" + p + ")"
	}
	return strings.Join(parts, "|")
}

// MigrateTunnelRoutes moves legacy tunnel routes from host_settings.tunnel onto
// host routes with Publish enabled. Must run after Migrate has seeded stack
// routes so private targets can be resolved. Idempotent and safe on every boot.
func (s *Service) MigrateTunnelRoutes(ctx context.Context, src TunnelMigrationSource, notify MigrationNotifier) error {
	if s.readOnly || src == nil {
		return nil
	}
	unmigrated, err := func() ([]unmigratedTunnelRoute, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		legacy, present, err := src.LegacyTunnelRoutes(ctx)
		if err != nil || !present {
			return nil, err
		}
		if len(legacy) == 0 {
			return nil, src.ClearLegacyTunnelRoutes(ctx)
		}
		di, err := s.domainInfo(ctx)
		if err != nil {
			return nil, err
		}
		existing, err := s.st.Queries().ListRoutes(ctx)
		if err != nil {
			return nil, err
		}
		initialByHost := make(map[string]store.Route, len(existing))
		byHost := make(map[string]store.Route, len(existing))
		for _, r := range existing {
			k := strings.ToLower(r.Label + "." + r.Domain)
			initialByHost[k] = r
			byHost[k] = r
		}
		configured := make(map[string]bool, len(di.Domains))
		for _, d := range di.Domains {
			configured[d] = true
		}

		// Group legacy routes by normalized hostname, preserving order.
		type group struct {
			hostname string
			entries  []LegacyTunnelRoute
		}
		var groups []group
		groupIdx := map[string]int{}
		for _, r := range legacy {
			h := normalizeDomain(r.Hostname)
			if h == "" {
				continue
			}
			if idx, ok := groupIdx[h]; ok {
				groups[idx].entries = append(groups[idx].entries, r)
			} else {
				groupIdx[h] = len(groups)
				groups = append(groups, group{hostname: h, entries: []LegacyTunnelRoute{r}})
			}
		}

		var skipped []unmigratedTunnelRoute
		now := s.now().UnixMilli()

		for _, g := range groups {
			label, dom, ok := strings.Cut(g.hostname, ".")
			if !ok || !labelRE.MatchString(label) || !domainRE.MatchString(dom) {
				for _, e := range g.entries {
					skipped = append(skipped, unmigratedTunnelRoute{Hostname: g.hostname, Target: strings.TrimSpace(e.Target)})
				}
				continue
			}
			if isDashboardHost(g.hostname, di.DashboardHost, di.Primary) {
				// Never publish the dashboard.
				continue
			}

			var (
				hasTarget bool
				chosen    store.Route
				paths     []string
				isPublic  bool
			)
			for _, e := range g.entries {
				rawTarget := strings.TrimSpace(e.Target)
				if isDashboardHost(rawTarget, di.DashboardHost, di.Primary) {
					continue
				}
				fullTarget := resolveLegacyTarget(rawTarget, di.Primary)
				targetRow, found := initialByHost[fullTarget]
				if !found {
					skipped = append(skipped, unmigratedTunnelRoute{Hostname: g.hostname, Target: rawTarget})
					continue
				}
				if !hasTarget {
					hasTarget = true
					chosen = targetRow
					paths = append(paths, e.Path)
					isPublic = isPublic || e.Public
					continue
				}
				if targetRow.Stack == chosen.Stack && targetRow.Port == chosen.Port {
					paths = append(paths, e.Path)
					isPublic = isPublic || e.Public
				} else {
					skipped = append(skipped, unmigratedTunnelRoute{Hostname: g.hostname, Target: rawTarget})
				}
			}
			if !hasTarget {
				continue
			}

			mergedPath := mergeTunnelPaths(paths)
			if mergedPath != "" {
				if _, err := regexp.Compile(mergedPath); err != nil || strings.ContainsAny(mergedPath, "\"\n") {
					skipped = append(skipped, unmigratedTunnelRoute{Hostname: g.hostname, Target: chosen.Label + "." + chosen.Domain})
					continue
				}
			}

			if !configured[dom] {
				if err := src.EnsureDomainInternal(ctx, dom); err != nil {
					return nil, err
				}
				configured[dom] = true
			}

			if cur, exists := byHost[g.hostname]; exists {
				if cur.Stack != chosen.Stack || cur.Port != chosen.Port {
					skipped = append(skipped, unmigratedTunnelRoute{Hostname: g.hostname, Target: chosen.Label + "." + chosen.Domain})
					continue
				}
				updated, err := s.st.Queries().UpdateRoute(ctx, store.UpdateRouteParams{
					ID:         cur.ID,
					Label:      cur.Label,
					Domain:     cur.Domain,
					Port:       cur.Port,
					MaxBody:    cur.MaxBody,
					Publish:    1,
					Public:     boolToInt(isPublic),
					TunnelPath: mergedPath,
					UpdatedAt:  now,
				})
				if err != nil {
					return nil, err
				}
				byHost[g.hostname] = updated
				continue
			}

			inserted, err := s.st.Queries().InsertRoute(ctx, store.InsertRouteParams{
				Label:      label,
				Domain:     dom,
				Stack:      chosen.Stack,
				Port:       chosen.Port,
				MaxBody:    chosen.MaxBody,
				GrantKey:   "",
				Publish:    1,
				Public:     boolToInt(isPublic),
				TunnelPath: mergedPath,
				CreatedAt:  now,
				UpdatedAt:  now,
			})
			if err != nil {
				return nil, err
			}
			byHost[g.hostname] = inserted
		}

		if err := src.ClearLegacyTunnelRoutes(ctx); err != nil {
			return nil, err
		}
		return skipped, nil
	}()
	if err != nil {
		return err
	}
	for _, u := range unmigrated {
		s.log.Warn("legacy tunnel route not migrated: target matched no host route", "hostname", u.Hostname, "target", u.Target)
		if notify != nil {
			notify.Emit(ctx, notifications.Message{
				Severity: notifications.Alert,
				Title:    fmt.Sprintf("Tunnel route %s was not migrated", u.Hostname),
				Body:     fmt.Sprintf("No host route matches target %s. Add a route on Routes and turn Publish on.", u.Target),
				Path:     "/routes",
				Event:    "host.tunnel_migration",
				Key:      "tunnel-migration:" + u.Hostname,
				Code:     notifications.CodeTunnelRouteNotMigrated,
				Fields:   notifications.Fields{"hostname": u.Hostname, "target": u.Target},
			})
		}
	}
	return nil
}
