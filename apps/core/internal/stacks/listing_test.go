package stacks

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestListManifest(t *testing.T) {
	t.Parallel()
	newer := fmt.Sprintf("1.%d", HostManifestMinor()+1)
	tests := []struct {
		name    string
		in      string
		want    Listing
		wantErr string // "" accepts
		tooNew  bool
	}{
		{
			name: "single app",
			in: `{"version":"1.1","name":"jellyfin","description":"A media server.","nixpkgs":"nixos-unstable",
				"services":[{"unit":"jellyfin.service","label":"Jellyfin","description":"Stream your media.","upstream":"https://jellyfin.org"}]}`,
			want: Listing{
				Name: "jellyfin", Description: "A media server.", Icon: "jellyfin", Version: "1.1",
				Apps: []ListedApp{{Unit: "jellyfin.service", Label: "Jellyfin", Description: "Stream your media.", Upstream: "https://jellyfin.org", Icon: "jellyfin"}},
			},
		},
		{
			name: "several apps, a grouped service and a support service",
			in: `{"version":"1.0","name":"arr","nixpkgs":"nixos-unstable",
				"services":[
					{"unit":"sonarr.service","label":"Sonarr","description":"Series.","icon":"https://example.org/sonarr.svg"},
					{"unit":"deluged.service","label":"Deluge","description":"Torrents.","with":["delugeweb.service","deluge-clean.timer"]},
					{"unit":"postgresql.service","label":"Database"},
					{"unit":"radarr.service","description":"Movies."}
				]}`,
			want: Listing{
				Name: "arr", Icon: "arr", Version: "1.0",
				Apps: []ListedApp{
					{Unit: "sonarr.service", Label: "Sonarr", Description: "Series.", Icon: "https://example.org/sonarr.svg"},
					{Unit: "deluged.service", Label: "Deluge", Description: "Torrents.", Icon: "deluged"},
					{Unit: "radarr.service", Label: "radarr", Description: "Movies.", Icon: "radarr"},
				},
			},
		},
		{
			name: "no service has a description",
			in:   `{"version":"1.0","name":"plain","nixpkgs":"nixos-unstable","health":{"units":["web.service"]}}`,
			want: Listing{Name: "plain", Icon: "plain", Version: "1.0", Apps: []ListedApp{}},
		},
		{
			name: "repo icons fall back to the first service's slug",
			in: `{"version":"1.0","name":"media","nixpkgs":"nixos-unstable","icon":"icons/media.svg",
				"services":[
					{"unit":"web.service","label":"Web","icon":"icons/web.png"},
					{"unit":"player.service","label":"Player","description":"Plays.","icon":"icons/player.svg"},
					{"unit":"extra.service","label":"Extra","description":"More.","icon":"extra-icon"}
				]}`,
			want: Listing{
				Name: "media", Icon: "extra-icon", Version: "1.0",
				Apps: []ListedApp{
					{Unit: "player.service", Label: "Player", Description: "Plays.", Icon: "extra-icon"},
					{Unit: "extra.service", Label: "Extra", Description: "More.", Icon: "extra-icon"},
				},
			},
		},
		{
			name: "repo icons with no slug to fall back to",
			in: `{"version":"1.0","name":"box","nixpkgs":"nixos-unstable","icon":"icon.svg",
				"services":[{"unit":"App_1.service","label":"App","description":"An app.","icon":"icons/app.svg"}]}`,
			want: Listing{
				Name: "box", Version: "1.0",
				Apps: []ListedApp{{Unit: "App_1.service", Label: "App", Description: "An app."}},
			},
		},
		{
			name: "URL stack icon kept",
			in: `{"version":"1.0","name":"site","nixpkgs":"nixos-unstable","icon":"https://example.org/site.png",
				"services":[{"unit":"site.service","description":"A site."}]}`,
			want: Listing{
				Name: "site", Icon: "https://example.org/site.png", Version: "1.0",
				Apps: []ListedApp{{Unit: "site.service", Label: "site", Description: "A site.", Icon: "site"}},
			},
		},
		{name: "invalid manifest", in: `{"version":"1.0","name":"bad","nixpkgs":"nixos-unstable","icon":"no good"}`, wantErr: "icon"},
		{name: "not JSON", in: `{`, wantErr: ""},
		{name: "newer manifest failing a rule", in: manifestAt(newer, loopbackFrom), wantErr: "overlaps loopback", tooNew: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ListManifest([]byte(tt.in))
			var tn *ManifestTooNewError
			if errors.As(err, &tn) != tt.tooNew {
				t.Errorf("err = %v (%T), too new = %v", err, err, tt.tooNew)
			}
			if tt.wantErr != "" || tt.want.Name == "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("listing =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func TestValidIconSlug(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{"jellyfin": true, "home-assistant": true, "": false, "Jelly": false, "a.svg": false, "-x": false} {
		if got := ValidIconSlug(s); got != want {
			t.Errorf("ValidIconSlug(%q) = %v, want %v", s, got, want)
		}
	}
}
