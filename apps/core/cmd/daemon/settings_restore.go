package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"homelab-ngx.com/core/internal/backups"
	"homelab-ngx.com/core/internal/hostcfg"
	"homelab-ngx.com/core/internal/memprofile"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/powermeter"
	"homelab-ngx.com/core/internal/powerprofile"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/storage"
)

// settingsTargets adapts the services that own a server snapshot's sections
// to the backups' settings restore (D15).
func settingsTargets(stor *storage.Service, host *hostcfg.Service, channels *notifications.Channels,
	st *stacks.Service, pp *powerprofile.Service, mp *memprofile.Service, pm *powermeter.Service) backups.SettingsTargets {
	return backups.SettingsTargets{
		Arrays: func(ctx context.Context, in []backups.ServerSnapshotArray) []backups.ServerSettingsArray {
			req := make([]storage.RestoredArray, 0, len(in))
			for _, a := range in {
				req = append(req, storage.RestoredArray{UUID: a.UUID, Role: a.Role, Label: a.Label})
			}
			res := stor.RestoreArrays(ctx, req)
			out := make([]backups.ServerSettingsArray, 0, len(res))
			for _, r := range res {
				out = append(out, backups.ServerSettingsArray{
					Uuid: r.UUID, Label: r.Label, Outcome: backups.ServerSettingsArrayOutcome(r.Outcome), Error: r.Error,
				})
			}
			return out
		},
		SSHKeys: func(ctx context.Context, in backups.ServerSnapshotSSHKeys) error {
			keys := stacks.ExportedSSHKeys{KnownHosts: in.KnownHosts, Keys: make([]stacks.ExportedSSHKey, 0, len(in.Keys))}
			for _, k := range in.Keys {
				keys.Keys = append(keys.Keys, stacks.ExportedSSHKey{Name: k.Name, PrivateKey: k.PrivateKey, PublicKey: k.PublicKey})
			}
			return st.ImportSSHKeys(ctx, keys)
		},
		Notifications: func(ctx context.Context, in []backups.ServerSnapshotChannel) error {
			chans := make([]notifications.ChannelInput, 0, len(in))
			for _, c := range in {
				enabled, filter := c.Enabled, c.Filter
				chans = append(chans, notifications.ChannelInput{
					Name: c.Name, Kind: c.Kind, Enabled: &enabled, Server: c.Server, Topic: c.Topic,
					URL: c.URL, CertSHA256: c.CertSHA256, Token: c.Token, Filter: &filter,
				})
			}
			return channels.Replace(ctx, chans)
		},
		HostSettings: func(ctx context.Context, in []backups.ServerSnapshotHostSetting) (restored, kept []string, err error) {
			return restoreHostSettings(ctx, in, host, pp, mp, pm)
		},
	}
}

// restoreHostSettings replaces each host settings section through the
// service that owns it, so each one is checked and applied now. The network
// section, and any section this core does not know, are kept.
func restoreHostSettings(ctx context.Context, in []backups.ServerSnapshotHostSetting, host *hostcfg.Service,
	pp *powerprofile.Service, mp *memprofile.Service, pm *powermeter.Service) (restored, kept []string, err error) {
	restored, kept = []string{}, []string{}
	var own []hostcfg.RestoredSection
	var errs []error
	for _, r := range in {
		var serr error
		switch {
		case hostcfg.Restorable(r.Section):
			own = append(own, hostcfg.RestoredSection{Section: r.Section, Value: r.Value, Secret: r.Secret})
			continue
		case r.Section == "power":
			var v powerprofile.PowerProfileSettings
			if serr = json.Unmarshal(r.Value, &v); serr == nil {
				_, serr = pp.Set(ctx, v)
			}
		case r.Section == "memory":
			var v memprofile.MemoryProfileSettings
			if serr = json.Unmarshal(r.Value, &v); serr == nil {
				_, serr = mp.Set(ctx, v)
			}
		case r.Section == "power_meter":
			var v powermeter.PowerMeterSet
			if serr = json.Unmarshal(r.Value, &v); serr == nil {
				token := r.Secret
				v.Token = &token
				_, serr = pm.Set(ctx, v)
			}
		default:
			kept = append(kept, r.Section)
			continue
		}
		if serr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Section, serr))
			continue
		}
		restored = append(restored, r.Section)
	}
	done, herr := host.RestoreSections(ctx, own)
	if herr != nil {
		errs = append(errs, herr)
	}
	restored = append(restored, done...)
	slices.Sort(restored)
	slices.Sort(kept)
	return restored, kept, errors.Join(errs...)
}
