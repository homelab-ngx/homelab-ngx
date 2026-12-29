package stacks

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"homelab-ngx.com/core/internal/store"
)

func TestImageVersionReadsOCILabelElseTag(t *testing.T) {
	t.Parallel()
	ref := func(s string) imageRef {
		r, err := parseImageRef(s)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, c := range []struct {
		name, ref string
		labels    imageLabels
		want      string
	}{
		// OCI label wins and is shown as written, else the pin's tag, else blank.
		{"shelfmark", "ghcr.io/calibrain/calibre-web-automated-book-downloader:1.7.0@sha256:6544", imageLabels{"org.opencontainers.image.version": "1.7.0"}, "1.7.0"},
		{"watchstate kept as written", "ghcr.io/arabcoders/watchstate:v1.10.12@sha256:4f3f", imageLabels{"org.opencontainers.image.version": "v1.10.12-amd64"}, "v1.10.12-amd64"},
		{"homarr says main", "ghcr.io/homarr-labs/homarr:v2.16.0@sha256:8f69", imageLabels{"org.opencontainers.image.version": "main"}, "main"},
		{"frigate falls back to tag", "ghcr.io/blakeblackshear/frigate:0.18.2@sha256:fd60", nil, "0.18.2"},
		{"frigate has no labels or tag", "ghcr.io/blakeblackshear/frigate@sha256:fd60", nil, ""},
		{"no special case for lsio build_version", "docker.io/crocodilestick/calibre-web-automated:v4.0.8@sha256:5e00",
			imageLabels{"org.opencontainers.image.version": "e8a527a2-ls87", "build_version": "Version:- v4.0.8 Build-date:- 2026-09-28"}, "e8a527a2-ls87"},
		{"non-semver tag shown as written", "ghcr.io/o/app:main@sha256:aaaa", nil, "main"},
		{"blank label falls back to tag", "ghcr.io/o/app:2.4.1@sha256:aaaa", imageLabels{"org.opencontainers.image.version": "  "}, "2.4.1"},
	} {
		if got := versionOf(ref(c.ref), c.labels); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParseImageRef(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]imageRef{
		"nginx:1.27":                    {registry: "docker.io", repo: "library/nginx", tag: "1.27"},
		"docker.io/a/b@sha256:ff":       {registry: "docker.io", repo: "a/b", digest: "sha256:ff"},
		"ghcr.io/a/b/c:v1@sha256:ff":    {registry: "ghcr.io", repo: "a/b/c", tag: "v1", digest: "sha256:ff"},
		"localhost:5000/app@sha256:ff":  {registry: "localhost:5000", repo: "app", digest: "sha256:ff"},
		"quay.io/org/app:2.0.0-alpine3": {registry: "quay.io", repo: "org/app", tag: "2.0.0-alpine3"},
	} {
		got, err := parseImageRef(in)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", in, got, err, want)
		}
	}
}

// TestRegistryReadsTheLabelsOfThePinnedImage plays a registry that wants an
// anonymous token and serves an index, then the linux/amd64 manifest, then
// its config.
func TestRegistryReadsTheLabelsOfThePinnedImage(t *testing.T) {
	allowLocalAddrs(t)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") != "repository:o/app:pull" {
				t.Errorf("token scope %q", r.URL.RawQuery)
			}
			json.NewEncoder(w).Encode(map[string]string{"token": "t0k"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer t0k" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/o/app/manifests/sha256:index":
			w.Write([]byte(`{"manifests":[{"digest":"sha256:arm","platform":{"os":"linux","architecture":"arm64"}},
				{"digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"}}]}`))
		case "/v2/o/app/manifests/sha256:amd":
			w.Write([]byte(`{"config":{"digest":"sha256:cfg"}}`))
		case "/v2/o/app/blobs/sha256:cfg":
			w.Write([]byte(`{"config":{"Labels":{"org.opencontainers.image.version":"3.2.1"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	v, err := registryImageVersion(context.Background(), testTLS(srv), host+"/o/app@sha256:index")
	if err != nil || v != "3.2.1" {
		t.Fatalf("version %q, %v", v, err)
	}
	if v, err := registryImageVersion(context.Background(), testTLS(srv), "o/app:1.0"); err != nil || v != "1.0" {
		t.Errorf("an unpinned tag: %q, %v", v, err)
	}
}

func testTLS(srv *httptest.Server) *tls.Config {
	return srv.Client().Transport.(*http.Transport).TLSClientConfig
}

// TestRegistryOnALocalAddressIsNotAsked: an image a stack's commit pins
// cannot point the daemon at loopback or the LAN.
func TestRegistryOnALocalAddressIsNotAsked(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	_, err := registryImageVersion(context.Background(), testTLS(srv), strings.TrimPrefix(srv.URL, "https://")+"/o/app@sha256:aa")
	if err == nil || !strings.Contains(err.Error(), "not public") || hits.Load() != 0 {
		t.Fatalf("err = %v, hits %d; want the address refused", err, hits.Load())
	}
}

// TestRegistryCannotSendTheDaemonToALocalAddress plays a public registry
// (the first address dialled) that sends the daemon on, by a redirect or a
// token realm, to a local one (every later address).
func TestRegistryCannotSendTheDaemonToALocalAddress(t *testing.T) {
	var hits atomic.Int32
	local := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer local.Close()
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer plain.Close()
	prev := fetchAddrOK
	t.Cleanup(func() { fetchAddrOK = prev })
	for name, c := range map[string]struct {
		send func(http.ResponseWriter, *http.Request)
		want string
	}{
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, local.URL+r.URL.Path, http.StatusFound)
		}, "not public"},
		"token realm": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+local.URL+`/token"`)
			w.WriteHeader(http.StatusUnauthorized)
		}, "not public"},
		"http redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
		}, "not https"},
	} {
		dials := 0
		fetchAddrOK = func(netip.Addr) bool { dials++; return dials == 1 }
		reg := httptest.NewTLSServer(http.HandlerFunc(c.send))
		// Both servers trust the same httptest certificate.
		_, err := registryImageVersion(context.Background(), testTLS(reg), strings.TrimPrefix(reg.URL, "https://")+"/o/app@sha256:aa")
		reg.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) || hits.Load() != 0 {
			t.Errorf("%s: err = %v, hits %d; want %q", name, err, hits.Load(), c.want)
		}
	}
}

func TestTheRunningGenerationShowsItsAppsAndImages(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newV13Runtime(t)
	ctx := context.Background()
	svc.evalAppVersions = func(_ context.Context, _ store.Stack, _, _ string, _ Manifest, pkgs []string) (map[string]string, error) {
		out := map[string]string{"image:homarr": "ghcr.io/homarr-labs/homarr@sha256:8f69", "image:watchstate": "ghcr.io/arabcoders/watchstate@sha256:4f3f"}
		for _, p := range pkgs {
			out[p] = "1.0"
		}
		return out, nil
	}
	var mu sync.Mutex
	asked := map[string]int{}
	down := true
	svc.imageVersion = func(_ context.Context, ref string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked[ref]++
		if down {
			return "", errors.New("registry down")
		}
		if strings.Contains(ref, "watchstate") {
			return "v1.10.12", nil
		}
		return "", nil // homarr says no version
	}
	if _, err := svc.checkUpdates(ctx, true); err != nil {
		t.Fatal(err)
	}
	s, _ := svc.Get(ctx, "immich")
	if want := []StackAppVersion{{Name: "immich", Version: "1.0", Unit: "immich-server.service"}}; !slices.Equal(s.AppVersions, want) {
		t.Fatalf("with the registry down: %+v", s.AppVersions)
	}
	down = false
	for range 2 {
		if _, err := svc.checkUpdates(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	s, _ = svc.Get(ctx, "immich")
	want := []StackAppVersion{{Name: "immich", Version: "1.0", Unit: "immich-server.service"}, {Name: "watchstate", Version: "v1.10.12", Image: "ghcr.io/arabcoders/watchstate@sha256:4f3f"}}
	if !slices.Equal(s.AppVersions, want) {
		t.Fatalf("app versions = %+v", s.AppVersions)
	}
	mu.Lock()
	defer mu.Unlock()
	// Asked again after the failure, then never: an image with no version
	// is an answer too.
	if asked["ghcr.io/homarr-labs/homarr@sha256:8f69"] != 2 || asked["ghcr.io/arabcoders/watchstate@sha256:4f3f"] != 2 {
		t.Errorf("asked %v", asked)
	}
}

func TestAppName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"mealie": "mealie", "python3Packages.example": "example", "config.services.mealie.package": "mealie",
		"config.services.authelia.instances.main.package": "authelia",
		"config.programs.example.package":                 "example",
		"config.virtualisation.example.package":           "example",
	} {
		if got := AppName(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
