package stacks

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
)

// urlIconServer is a TLS server answering every request with typ and body,
// and an icon cache that trusts it.
func urlIconServer(t *testing.T, typ, body string) (*iconCache, *httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if typ != "" {
			w.Header().Set("Content-Type", typ)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c := newIconCache(filepath.Join(t.TempDir(), "icons"), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.client = srv.Client()
	return c, srv, &hits
}

// allowLocalIconURLs lets icon URLs reach the test server on 127.0.0.1. It
// swaps a package variable, so the test calling it must not be parallel.
func allowLocalIconURLs(t *testing.T) {
	t.Helper()
	prev := iconURLAddrOK
	iconURLAddrOK = func(netip.Addr) bool { return true }
	t.Cleanup(func() { iconURLAddrOK = prev })
}

func wantIconProblem(t *testing.T, err error, code string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Code != code {
		t.Fatalf("err = %v (%T), want %s", err, err, code)
	}
}

func TestURLIconFetchedOnceAndKept(t *testing.T) {
	allowLocalIconURLs(t)
	c, srv, hits := urlIconServer(t, "image/svg+xml; charset=utf-8", testSVG)
	u := srv.URL + "/logo"
	for range 2 {
		ic, err := c.fromURL(u)
		if err != nil || ic.Type != "image/svg+xml" || string(ic.Data) != testSVG {
			t.Fatalf("got %+v %v", ic, err)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
	kept := filepath.Join(c.dir, urlIconName(u)+".svg")
	if b, err := os.ReadFile(kept); err != nil || string(b) != testSVG {
		t.Errorf("kept: %q %v", b, err)
	}
	if !strings.Contains(filepath.Base(kept), ".") || slugRE.MatchString(strings.TrimSuffix(filepath.Base(kept), ".svg")) {
		t.Errorf("%s could be a slug's file", kept)
	}
	// A restarted daemon serves it from the folder without asking again.
	srv.Close()
	fresh := newIconCache(c.dir, nil, c.log)
	if ic, err := fresh.fromURL(u); err != nil || string(ic.Data) != testSVG {
		t.Errorf("from the folder: %+v %v", ic, err)
	}
}

func TestURLIconGenericTypeTakesTheExtension(t *testing.T) {
	allowLocalIconURLs(t)
	c, srv, _ := urlIconServer(t, "application/octet-stream", "png bytes")
	ic, err := c.fromURL(srv.URL + "/icons/app.PNG")
	if err != nil || ic.Type != "image/png" {
		t.Fatalf("got %+v %v", ic, err)
	}
	if _, err := os.Stat(filepath.Join(c.dir, urlIconName(srv.URL+"/icons/app.PNG")+".png")); err != nil {
		t.Error(err)
	}
}

func TestURLIconRefusesOtherTypes(t *testing.T) {
	allowLocalIconURLs(t)
	c, srv, hits := urlIconServer(t, "text/html", "<html>")
	_, err := c.fromURL(srv.URL + "/icon.svg")
	wantIconProblem(t, err, "no_icon")
	// The miss is remembered.
	_, err = c.fromURL(srv.URL + "/icon.svg")
	wantIconProblem(t, err, "no_icon")
	if n := hits.Load(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
	entries, _ := os.ReadDir(c.dir)
	if len(entries) != 0 {
		t.Errorf("kept %v", entries)
	}
}

func TestURLIconTooLarge(t *testing.T) {
	allowLocalIconURLs(t)
	c, srv, _ := urlIconServer(t, "image/png", strings.Repeat("x", maxSlugIcon+1))
	_, err := c.fromURL(srv.URL + "/big.png")
	wantIconProblem(t, err, "icon_fetch_failed")
}

func TestURLIconRedirectMustBeHTTPS(t *testing.T) {
	allowLocalIconURLs(t)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte(testSVG))
	}))
	t.Cleanup(plain.Close)
	srv := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/icon.svg", http.StatusFound))
	t.Cleanup(srv.Close)
	c := newIconCache("", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.client = srv.Client()
	_, err := c.fromURL(srv.URL + "/icon.svg")
	if err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("err = %v, want the http redirect refused", err)
	}
}

func TestURLIconNotHTTPS(t *testing.T) {
	t.Parallel()
	c := newIconCache("", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, u := range []string{"http://example.org/a.svg", "jellyfin", "icons/a.svg", "https://", "https://exa mple.org/a.svg"} {
		_, err := c.fromURL(u)
		wantIconProblem(t, err, "no_icon")
	}
}

func TestURLIconRefusesALocalAddress(t *testing.T) {
	t.Parallel()
	c, srv, hits := urlIconServer(t, "image/svg+xml", testSVG)
	_, err := c.fromURL(srv.URL + "/icon.svg")
	wantIconProblem(t, err, "no_icon")
	if !strings.Contains(err.Error(), "not public") {
		t.Errorf("err = %v, want the address refused", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests reached the server", n)
	}
}

func TestPublicAddr(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		"93.184.216.34": true, "2606:2800:220:1::1": true,
		"127.0.0.1": false, "::1": false, "10.1.2.3": false, "192.168.1.1": false, "172.16.0.1": false,
		"169.254.169.254": false, "fe80::1": false, "fd00::1": false, "0.0.0.0": false, "::": false,
		"224.0.0.1": false, "ff02::1": false, "100.100.1.1": false, "::ffff:127.0.0.1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(s)); got != want {
			t.Errorf("publicAddr(%s) = %v, want %v", s, got, want)
		}
	}
}
