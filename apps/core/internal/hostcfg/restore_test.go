package hostcfg

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/agefile"
)

// A restored section replaces the stored one with its secret sealed to this
// host, the settings are applied, and the network section stays as it is.
func TestRestoreSections(t *testing.T) {
	t.Parallel()
	s, st, rec := newService(t)
	ctx := context.Background()
	if _, err := s.SetNetwork(ctx, Network{IPv4: IPv4{Mode: "dhcp"}}); err != nil {
		t.Fatal(err)
	}
	applied := len(rec.got)
	got, err := s.RestoreSections(ctx, []RestoredSection{
		{Section: "domain", Value: json.RawMessage(`{"domain":"home.example.com","dns_provider":"cloudflare"}`),
			Secret: `{"credentials":{"api_token":"cf-secret"}}`},
		{Section: "network", Value: json.RawMessage(`{"ipv4":{"mode":"static","address":"10.9.9.9/24"}}`)},
		{Section: "power", Value: json.RawMessage(`{"profile":"quiet"}`)},
	})
	if err != nil || !slices.Equal(got, []string{"domain"}) {
		t.Fatalf("restored = %v %v", got, err)
	}
	if len(rec.got) != applied+1 || rec.got[len(rec.got)-1].DomainCredentials["home.example.com"]["api_token"] != "cf-secret" {
		t.Fatalf("the restored settings were not applied: %+v", rec.got[len(rec.got)-1])
	}
	v, _ := s.Values(ctx)
	if v.Domain != "home.example.com" {
		t.Fatalf("domain = %q", v.Domain)
	}
	rows, _ := st.Queries().ListHostSettings(ctx)
	for _, r := range rows {
		switch r.Section {
		case "domain":
			if strings.Contains(string(r.Secret), "cf-secret") {
				t.Fatal("the restored token is stored in the clear")
			}
			if _, err := agefile.Open(s.keyFile, r.Secret); err != nil {
				t.Fatalf("the restored secret does not open with this host's key: %v", err)
			}
		case "network":
			if strings.Contains(r.Value, "10.9.9.9") {
				t.Fatal("the network section was replaced")
			}
		case "power":
			t.Fatal("a section another service owns was written")
		}
	}
	if _, err := s.RestoreSections(ctx, []RestoredSection{{Section: "host", Value: json.RawMessage(`[]`)}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a value that is not an object: %v", err)
	}
}
