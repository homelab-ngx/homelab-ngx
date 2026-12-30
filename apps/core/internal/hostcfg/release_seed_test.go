package hostcfg

import (
	"testing"

	"homelab-ngx.com/core/internal/store/storetest"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'host'`, Host{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'domain'`, Domains{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'network'`, Network{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'firewall'`, Firewall{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'wireguard'`, WireGuard{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'tunnel'`, Tunnel{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'tailscale'`, Tailscale{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'ddns'`, DDNS{}, "status")
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'time'`, Time{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'console'`, storedConsole{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'smtp'`, SMTP{})
	storetest.SeedHas(t, `SELECT value FROM host_settings WHERE section = 'signin'`, storedSignin{})
}
