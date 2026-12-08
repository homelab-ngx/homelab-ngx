package stacks

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"homelab-ngx.com/core/internal/httpx"
)

// maxIconRedirects bounds the redirects an icon URL may take.
const maxIconRedirects = 3

// URLIcon returns the image at an https icon URL, fetched by the daemon and
// kept in the same on-disk cache as slug icons (keyed by the URL's sha256),
// with the same in-flight dedup and miss/error back-off as slugs.
func (s *Service) URLIcon(url string) (Icon, error) {
	return s.icons.fromURL(url)
}

// fromURL serves an icon at an https URL: from dir when it was fetched
// before, otherwise downloaded once. Like slug, a URL with no icon is
// remembered for iconMissFor and a failed download for iconErrFor.
func (c *iconCache) fromURL(u string) (Icon, error) {
	if IconKind(u) != IconURL || validIcon(u) != nil {
		return Icon{}, noIcon("%q is not an https icon URL", u)
	}
	name := urlIconName(u)
	if ic, ok := c.urlOnDisk(name); ok {
		return ic, nil
	}
	key := "url " + u // a slug holds no space, so the keys stay apart
	c.mu.Lock()
	miss, ok := c.misses[key]
	c.mu.Unlock()
	if ok && c.now().Before(miss.until) {
		return Icon{}, miss.err
	}
	v, err, _ := c.flight.Do(key, func() (any, error) {
		if ic, ok := c.urlOnDisk(name); ok {
			return ic, nil
		}
		ic, ext, err := c.downloadURL(u)
		if err == nil {
			c.keep(name+ext, ic.Data)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			wait := iconErrFor
			var p *httpx.Problem
			if errors.As(err, &p) && p.Code == "no_icon" {
				wait = iconMissFor
			}
			c.misses[key] = iconMiss{until: c.now().Add(wait), err: err}
			return nil, err
		}
		delete(c.misses, key)
		return ic, nil
	})
	if err != nil {
		return Icon{}, err
	}
	return v.(Icon), nil
}

// urlIconName is the file name an icon URL is kept under, before its
// extension. It holds a dot, which a slug cannot, so it never names a
// slug's file.
func urlIconName(u string) string {
	sum := sha256.Sum256([]byte(u))
	return "url." + hex.EncodeToString(sum[:])
}

// urlOnDisk is the URL's icon as fetched before.
func (c *iconCache) urlOnDisk(name string) (Icon, bool) {
	if c.dir == "" {
		return Icon{}, false
	}
	for _, ext := range iconExts {
		if data, err := os.ReadFile(filepath.Join(c.dir, name+ext)); err == nil {
			return Icon{Type: iconTypes[ext], Data: data}, true
		}
	}
	return Icon{}, false
}

// downloadURL fetches u and returns the icon with the extension it is kept
// under. The request is not tied to the caller's, as in download.
func (c *iconCache) downloadURL(u string) (Icon, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), iconFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Icon{}, "", noIcon("%q is not an https icon URL", u)
	}
	res, err := c.urlClient().Do(req)
	if errors.Is(err, errIconAddr) {
		return Icon{}, "", noIcon("%s: %v", u, err)
	}
	if err != nil {
		return Icon{}, "", httpx.BadGateway("icon_fetch_failed", "fetching icon %s: %v", u, err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return Icon{}, "", noIcon("%s answered %s", u, res.Status)
	case res.StatusCode != http.StatusOK:
		return Icon{}, "", httpx.BadGateway("icon_fetch_failed", "fetching icon %s: it answered %s", u, res.Status)
	}
	ext := urlIconExt(res.Header.Get("Content-Type"), req.URL.Path)
	if ext == "" {
		return Icon{}, "", noIcon("%s is not an SVG, PNG or WebP image (%q)", u, res.Header.Get("Content-Type"))
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxSlugIcon+1))
	if err != nil {
		return Icon{}, "", httpx.BadGateway("icon_fetch_failed", "fetching icon %s: %v", u, err)
	}
	if len(data) > maxSlugIcon {
		return Icon{}, "", httpx.BadGateway("icon_fetch_failed", "fetching icon %s: it is larger than %d KiB", u, maxSlugIcon>>10)
	}
	return Icon{Type: iconTypes[ext], Data: data}, ext, nil
}

// urlIconExt is the extension of the icon type a response is served as:
// from its Content-Type, or from the URL path's extension when the type is
// generic. "" refuses it.
func urlIconExt(contentType, urlPath string) string {
	mt, _, _ := mime.ParseMediaType(contentType)
	switch mt {
	case "", "application/octet-stream", "binary/octet-stream", "text/plain":
		ext := strings.ToLower(path.Ext(urlPath))
		if iconTypes[ext] != "" {
			return ext
		}
		return ""
	}
	for ext, typ := range iconTypes {
		if typ == mt {
			return ext
		}
	}
	return ""
}

// errIconAddr is an icon URL that leads to an address the daemon does not
// fetch from.
var errIconAddr = errors.New("the address is not public")

// iconURLAddrOK says whether the daemon may fetch an icon from addr. Tests
// replace it to reach a local server.
var iconURLAddrOK = publicAddr

// sharedAddrSpace is 100.64.0.0/10, the carrier-grade NAT range overlay
// networks such as Tailscale use.
var sharedAddrSpace = netip.MustParsePrefix("100.64.0.0/10")

// publicAddr refuses loopback, private, link-local, unspecified, multicast
// and shared (100.64.0.0/10) addresses, so a manifest cannot point the
// daemon at the LAN.
func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && !a.IsLoopback() && !a.IsPrivate() && !a.IsLinkLocalUnicast() &&
		!a.IsLinkLocalMulticast() && !a.IsInterfaceLocalMulticast() && !a.IsMulticast() &&
		!a.IsUnspecified() && !sharedAddrSpace.Contains(a)
}

// urlClient is the client icon URLs are fetched with. Every connection,
// redirects' too, is checked against iconURLAddrOK after the name is
// resolved, and no proxy is used, so the check sees the address dialled.
// It trusts what c.client trusts.
func (c *iconCache) urlClient() *http.Client {
	var tlsConf *tls.Config
	if t, ok := c.client.Transport.(*http.Transport); ok && t.TLSClientConfig != nil {
		tlsConf = t.TLSClientConfig.Clone()
	}
	dialer := &net.Dialer{
		Timeout: iconFetchTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !iconURLAddrOK(ap.Addr()) {
				return fmt.Errorf("%s: %w", address, errIconAddr)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: iconFetchTimeout,
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			TLSClientConfig:     tlsConf,
			TLSHandshakeTimeout: iconFetchTimeout,
			DisableKeepAlives:   true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxIconRedirects {
				return fmt.Errorf("more than %d redirects", maxIconRedirects)
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("a redirect to %s is not https", (&url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host}).String())
			}
			return nil
		},
	}
}
