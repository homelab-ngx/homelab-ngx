// Package hostcfg keeps the image host's own settings (#96): host name and
// time zone, domain and HTTPS, LAN, firewall openings, the WireGuard VPN,
// the Cloudflare tunnel's routes and Tailscale. They live in SQLite, secrets
// sealed to the host's age key, and the daemon writes what the host reads
// from them (apply.go). A NixOS host shows the values of its NixOS
// configuration instead, read-only.
package hostcfg

import (
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Managed says who owns a host's settings.
type Managed string

const (
	// ManagedImage: the daemon keeps and applies them.
	ManagedImage Managed = "image"
	// ManagedNixOS: the NixOS configuration does; the API is read-only.
	ManagedNixOS Managed = "nixos"
)

// Schema documents Managed as its enum.
func (Managed) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{string(ManagedImage), string(ManagedNixOS)}}
}

// HostSettings is every section as the API shows it: no secrets.
type HostSettings struct {
	Managed   Managed   `json:"managed" doc:"image: set here and applied by the daemon. nixos: from the host's NixOS configuration, read-only."`
	Host      Host      `json:"host"`
	Domain    Domains   `json:"domain"`
	Network   Network   `json:"network"`
	Firewall  Firewall  `json:"firewall"`
	WireGuard WireGuard `json:"wireguard"`
	Tunnel    Tunnel    `json:"tunnel"`
	Tailscale Tailscale `json:"tailscale"`
	DDNS      DDNS      `json:"ddns"`
	SMTP      SMTP      `json:"smtp"`
	Signin    Signin    `json:"signin"`
	Time      Time      `json:"time"`
	Console   Console   `json:"console"`
	// Wired is read from the host for every answer; it is not a setting.
	Wired []Interface `json:"wired" readOnly:"true" doc:"The host's wired network interfaces. Each wakes the host on a magic packet sent to its MAC address (Wake-on-LAN), where the firmware allows it."`
	// TimeSync is read from the host for every answer; it is not a setting.
	TimeSync TimeSync `json:"time_sync" readOnly:"true"`
	// Applied is when the daemon last wrote the host's files, and what failed.
	Applied Applied `json:"applied"`
}

// Interface is one of the host's wired network interfaces.
type Interface struct {
	Name string `json:"name" doc:"The interface's name, such as enp5s0."`
	MAC  string `json:"mac" doc:"Its MAC address, such as d8:43:ae:00:11:22."`
	// Addresses are read with the interface; they are not a setting.
	Addresses []string `json:"addresses" doc:"Its IPv4 addresses on the LAN, such as 192.168.1.20."`
	Subnets   []string `json:"subnets" doc:"The IPv4 subnets those addresses are in, such as 192.168.1.0/24: what the LAN's subnets usually are."`
}

// Applied is the last apply's outcome.
type Applied struct {
	At     *time.Time `json:"at,omitempty"`
	Errors []string   `json:"errors" doc:"What could not be applied; empty when everything was."`
}

// Host is the host's name and time zone.
type Host struct {
	Hostname string `required:"false" json:"hostname" doc:"One label: letters, digits and -. Empty keeps the image's (homelab)."`
	Timezone string `required:"false" json:"timezone" doc:"An IANA zone such as Europe/Stockholm; empty is UTC."`
	// Set with setHostSSH; setHostBasics keeps them.
	SSHKeys []string `required:"false" json:"ssh_keys,omitempty" doc:"Root's authorized SSH public keys (OpenSSH format), set with setHostSSH."`
}

// Clock is how the dashboard shows the time of day.
type Clock string

const (
	Clock12h Clock = "12h"
	// Clock24h is also a host's that never chose.
	Clock24h Clock = "24h"
)

// Schema documents Clock as its enum.
func (Clock) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{string(Clock12h), string(Clock24h)}}
}

// Time is how the dashboard shows the time and where the host gets it.
type Time struct {
	Clock Clock    `json:"clock" doc:"12h or 24h. A host that never chose is 24h."`
	NTP   []string `required:"false" json:"ntp" doc:"Up to four time servers (names or addresses) the host sets its clock from. Empty keeps the image's: Arch's pool."`
}

// TimeSync is whether the host's clock is set from a time server, and the
// state of a Sync Now request.
type TimeSync struct {
	Synced   bool       `json:"synced" doc:"The clock was set from a time server."`
	Server   string     `json:"server,omitempty" doc:"The server it was set from."`
	LastSync *time.Time `json:"last_sync,omitempty" doc:"When the clock last synced from a time server."`
	Syncing  bool       `json:"syncing,omitempty" doc:"A Sync Now request is waiting for a time server."`
	Failed   bool       `json:"failed,omitempty" doc:"The last Sync Now request did not sync in time."`
	CanSync  bool       `json:"can_sync,omitempty" doc:"The host's time service can be asked to sync now."`
}

// Console is the host's own screen and keyboard.
type Console struct {
	Keyboard string `required:"false" json:"keyboard" doc:"The keyboard layout on the host's console: an XKB layout such as se or de, from GET /host-settings/keyboard-layouts. Empty is us."`
}

// KeyboardLayout is one layout the console can use.
type KeyboardLayout struct {
	Name        string `json:"name" doc:"The XKB layout, such as se."`
	Description string `json:"description" doc:"Its name, such as Swedish."`
}

// KeyboardLayouts is the layouts the console can use.
type KeyboardLayouts struct {
	Layouts []KeyboardLayout `json:"layouts" doc:"Sorted by description; empty where the host has no XKB data."`
}

// SSHKeys is root's authorized SSH public keys.
type SSHKeys struct {
	Keys []string `json:"keys" doc:"One public key per entry, in OpenSSH format (ssh-ed25519 AAAA… comment)."`
}

// DNSProvider is the DNS-01 provider Caddy proves the domain with.
type DNSProvider string

const (
	DNSNone       DNSProvider = ""
	DNSCloudflare DNSProvider = "cloudflare"
	DNSPorkbun    DNSProvider = "porkbun"
	DNSDuckDNS    DNSProvider = "duckdns"
	DNSRoute53    DNSProvider = "route53"
)

// Schema documents DNSProvider as its enum.
func (DNSProvider) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{"", "cloudflare", "porkbun", "duckdns", "route53"}}
}

// dnsFields are each provider's credential fields, all secret.
var dnsFields = map[DNSProvider][]string{
	DNSCloudflare: {"api_token"},
	DNSPorkbun:    {"api_key", "api_secret_key"},
	DNSDuckDNS:    {"api_token"},
	DNSRoute53:    {"access_key_id", "secret_access_key"},
}

// Domain is one domain served by this host, with its own wildcard certificate.
type Domain struct {
	Name              string      `json:"name" doc:"The domain name, such as home.example.com."`
	ACMEEmail         string      `json:"acme_email,omitempty" doc:"Contact for the certificate authority; optional."`
	DNSProvider       DNSProvider `json:"dns_provider" doc:"Where the domain's DNS is hosted, for a wildcard certificate by DNS-01. Empty: a certificate from Caddy's own local authority."`
	DNSCredentialsSet bool        `json:"dns_credentials_set" doc:"The provider's credentials are stored; they are never shown."`
	Region            string      `json:"region,omitempty" doc:"route53 only: the AWS region."`
}

// Domains is the host's domains and the dashboard's label under the primary
// domain (the first in the list).
type Domains struct {
	// DashboardLabel is the dashboard's name under the primary domain.
	DashboardLabel string   `json:"dashboard_label" doc:"The dashboard's name under the primary domain; empty is homelab."`
	Domains        []Domain `json:"domains" doc:"The domains this host serves. The first is the primary: the dashboard, the :80 redirect and HOMELAB_DOMAIN use it."`
}

// Primary returns the primary domain (the first in the list), or the zero
// Domain and false when the host has no domains.
func (d Domains) Primary() (Domain, bool) {
	if len(d.Domains) == 0 {
		return Domain{}, false
	}
	return d.Domains[0], true
}

// PrimaryName returns the primary domain's name, or "" when the host has none.
func (d Domains) PrimaryName() string {
	if len(d.Domains) == 0 {
		return ""
	}
	return d.Domains[0].Name
}

// Names returns all configured domain names in order (primary first).
func (d Domains) Names() []string {
	out := make([]string, len(d.Domains))
	for i, dom := range d.Domains {
		out[i] = dom.Name
	}
	return out
}

// DomainSet is one domain in a DomainsSet update.
type DomainSet struct {
	Name        string      `json:"name" maxLength:"253" doc:"The domain name, such as home.example.com."`
	ACMEEmail   string      `json:"acme_email,omitempty" maxLength:"254"`
	DNSProvider DNSProvider `json:"dns_provider,omitempty"`
	Region      string      `json:"region,omitempty" maxLength:"64"`
	// DNSCredentials: absent keeps the stored ones for this domain (dropped
	// when the provider changes).
	DNSCredentials map[string]string `json:"dns_credentials,omitempty" doc:"The provider's fields: cloudflare and duckdns api_token; porkbun api_key and api_secret_key; route53 access_key_id and secret_access_key. Absent keeps the stored ones for this domain."`
}

// DomainsSet changes the domain section.
type DomainsSet struct {
	DashboardLabel string      `json:"dashboard_label,omitempty" maxLength:"63" doc:"The dashboard's name under the primary domain; empty is homelab."`
	Domains        []DomainSet `json:"domains" required:"false" doc:"The domains this host serves. The first is the primary."`
}

// Network is what the host calls its LAN.
type Network struct {
	LAN  []string `json:"lan" doc:"The LAN's IPv4 subnets, such as 192.168.1.0/24: the clients a stack's port grant from lan lets through."`
	IPv4 IPv4     `required:"false" json:"ipv4" doc:"The wired interfaces' IPv4 address: from DHCP, or static."`
}

// IPv4 is how the host gets its address on the wired interfaces.
type IPv4 struct {
	Mode    string   `json:"mode" enum:"dhcp,static" doc:"dhcp (the default) or static."`
	Address string   `required:"false" json:"address,omitempty" doc:"With static: the address and prefix, such as 192.168.1.20/24."`
	Gateway string   `required:"false" json:"gateway,omitempty" doc:"With static: the default gateway."`
	DNS     []string `required:"false" json:"dns,omitempty" doc:"With static: up to three DNS servers."`
}

// Opening is one port the host firewall lets in.
type Opening struct {
	Port  int      `json:"port" minimum:"1" maximum:"65535"`
	Proto string   `json:"proto" enum:"tcp,udp"`
	From  []string `required:"false" json:"from" doc:"IPv4 subnets allowed; empty is anyone."`
	Note  string   `json:"note,omitempty" maxLength:"200"`
}

// Firewall is the host firewall's openings. SSH (22), HTTP and HTTPS (80,
// 443), the VPN's port and DHCP are always open; everything else that is
// not answered traffic is dropped.
type Firewall struct {
	Openings []Opening `json:"openings"`
}

// Peer is one WireGuard client.
type Peer struct {
	Name      string `json:"name" minLength:"1" maxLength:"64"`
	PublicKey string `json:"public_key" doc:"The client's public key (base64)."`
	Address   string `json:"address" doc:"The client's address in the VPN, such as 10.10.0.2/32."`
}

// WireGuard is the host's VPN server for its own devices.
type WireGuard struct {
	Enabled    bool   `json:"enabled"`
	ListenPort int    `required:"false" json:"listen_port" doc:"UDP port; 0 is 51820."`
	Address    string `required:"false" json:"address" doc:"The host's address and the VPN's subnet, such as 10.10.0.1/24."`
	Endpoint   string `required:"false" json:"endpoint" doc:"How clients reach the host from outside, such as vpn.example.com:51820, for their configs."`
	// PublicKey is the server's; its private key is made on first enable.
	PublicKey string `json:"public_key,omitempty" doc:"The host's public key, for client configs. Made when the VPN is first turned on."`
	Peers     []Peer `json:"peers"`
}

// PublishedRoute is one host route with Publish turned on, as hostcfg reads it
// to render cloudflared's config, DNS records, live status and tiles.
type PublishedRoute struct {
	ID         int64
	Host       string
	Domain     string
	Public     bool
	TunnelPath string
}

// LegacyTunnelRoute is a tunnel route stored in host_settings before tunnel
// publishing moved onto host routes.
type LegacyTunnelRoute struct {
	Hostname string `json:"hostname"`
	Target   string `json:"target"`
	Path     string `json:"path,omitempty"`
	Public   bool   `json:"public,omitempty"`
}

// Tunnel is the Cloudflare tunnel connector; published routes live on the host
// routes table (internal/routes).
type Tunnel struct {
	Enabled        bool   `json:"enabled"`
	Name           string `json:"name,omitempty" doc:"The tunnel's name at Cloudflare, set at login."`
	TunnelID       string `json:"tunnel_id,omitempty" doc:"From the stored credentials."`
	Zone           string `json:"zone,omitempty" doc:"The zone approved at Cloudflare's login, such as example.net."`
	CredentialsSet bool   `json:"credentials_set" doc:"The tunnel's credentials file is stored; it is never shown."`
	DNSManaged     bool   `json:"dns_managed" doc:"The tunnel was connected through Cloudflare's login, so the host adds each published route's DNS record itself. Otherwise each record is added at Cloudflare by hand."`
}

// TunnelSet changes the tunnel connector.
type TunnelSet struct {
	Enabled bool `json:"enabled"`
	// Credentials: absent keeps the stored ones.
	Credentials *string `json:"credentials,omitempty" maxLength:"4096" doc:"The tunnel's credentials file (JSON with AccountTag, TunnelID and TunnelSecret), from cloudflared tunnel create. Absent keeps the stored one."`
}

// Tailscale is the host on a tailnet.
type Tailscale struct {
	Enabled         bool     `json:"enabled" doc:"Runs tailscaled. The host joins a tailnet through POST /host-settings/tailscale/login."`
	AdvertiseRoutes []string `required:"false" json:"advertise_routes" doc:"IPv4 subnets offered to the tailnet, such as the LAN."`
	ExitNode        bool     `required:"false" json:"exit_node" doc:"Offer this host as a Tailscale exit node (requires approval in the tailnet admin console)."`
	AcceptDNS       *bool    `required:"false" json:"accept_dns,omitempty" doc:"Use the tailnet's MagicDNS settings (default true)."`
	SSH             bool     `required:"false" json:"ssh" doc:"Allow SSH over Tailscale using tailnet ACLs."`
	LoginServer     string   `required:"false" json:"login_server,omitempty" maxLength:"256" doc:"Custom control server URL (https://...), such as Headscale. Empty uses Tailscale."`
}

// UseDNS reports whether tailnet DNS is enabled (nil defaults to true).
func (t Tailscale) UseDNS() bool { return t.AcceptDNS == nil || *t.AcceptDNS }
