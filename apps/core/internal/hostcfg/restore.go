package hostcfg

import (
	"context"
	"encoding/json"
	"slices"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/store"
)

// RestoredSection is one stored settings section from a server snapshot,
// with its secret in plain text (the JSON this service sealed).
type RestoredSection struct {
	Section string
	Value   json.RawMessage
	Secret  string
}

// restorableSections are the sections this service owns and a server
// snapshot's restore replaces. The network section is not one of them: its
// address and interface belong to the machine and the LAN it is on now, and
// replacing them could take the server off the address the owner restores
// it from.
var restorableSections = []string{
	"console", "ddns", "domain", "firewall", "host", "signin", "smtp", "tailscale", "time", "tunnel", "wireguard",
}

// Restorable reports whether RestoreSections replaces section.
func Restorable(section string) bool { return slices.Contains(restorableSections, section) }

// RestoreSections replaces the stored sections in that Restorable names with
// their values and secrets, then applies the settings once. It returns the
// sections it replaced; the others in in are left to their owners.
func (s *Service) RestoreSections(ctx context.Context, in []RestoredSection) ([]string, error) {
	if s.managed == ManagedNixOS {
		return nil, ErrManaged
	}
	type prepared struct {
		section string
		value   string
		sealed  []byte
	}
	var rows []prepared
	for _, r := range in {
		if !Restorable(r.Section) {
			continue
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(r.Value, &obj); err != nil {
			return nil, invalid("%s: the stored value is not an object", r.Section)
		}
		p := prepared{section: r.Section, value: string(r.Value)}
		if r.Secret != "" {
			sealed, err := agefile.Seal(s.keyFile, []byte(r.Secret))
			if err != nil {
				return nil, err
			}
			p.sealed = sealed
		}
		rows = append(rows, p)
	}
	if len(rows) == 0 {
		return []string{}, nil
	}
	now := s.now().UnixMilli()
	s.mu.Lock()
	err := s.st.Tx(ctx, func(q *store.Queries) error {
		for _, p := range rows {
			if err := q.UpsertHostSetting(ctx, store.UpsertHostSettingParams{
				Section: p.section, Value: p.value, Secret: p.sealed, UpdatedAt: now,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s.Apply(ctx)
	s.kickDDNS()
	out := make([]string, 0, len(rows))
	for _, p := range rows {
		out = append(out, p.section)
	}
	return out, nil
}
