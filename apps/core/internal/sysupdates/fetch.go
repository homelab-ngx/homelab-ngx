package sysupdates

// Releases: the host looks for a newer release on the release server
// once a day. A newer one is downloaded in the deploy unit (KindDownload),
// its SHA256SUMS checked against the release key and every file against its
// sum, and staged in the update folder as a build from main would be. The
// operator is told once and installs it from the Updates page; nothing
// installs by itself unless the operator set a time for it (boot.go).
//
// Every release has a core. Its image is its own or an older release's: a
// release whose image did not change names the image it reuses in
// /<v>/image. The host downloads the release's core when it is newer than
// its own, and the image, from that image's release, only when the image is
// newer than the host's. The two are staged apart.
//
// A download that stops keeps what it has (updates/.download/<version>) and
// the next one goes on from there with a range request. Before it starts,
// the file system must have room for what is left plus a reserve: /var is
// the host's state, and a full one stops the daemon.
//
// The server's layout (the release workflow publishes it):
//
//	/latest                                   the newest version
//	/<v>/SHA256SUMS, /<v>/SHA256SUMS.gpg      every file below, signed
//	/<v>/image                                the image's version I; absent: v
//	/<v>/core/homelab-core_<v>.raw            core extension
//	/<I>/homelab_<I>.efi                      UKI          } an image update,
//	/<I>/homelab_<I>.root*.raw                root, verity } in I's own sums
//	/<I>/homelab-ngx_<I>.img                  installer (never downloaded here)

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/notifications"
)

// KindDownload downloads the newest release into the update folder.
const KindDownload = "download"

// releaseKey is the public key releases are signed with (primary
// 74BE38EB9E1F070C2AF87E4481D74B7E90B6ADB0).
//
//go:embed release-signing.asc
var releaseKey []byte

const (
	defaultReleaseURL = "https://dl.homelab-ngx.com"
	// HOMELAB_RELEASE_URL and HOMELAB_RELEASE_KEYRING (an armored public key
	// file) point a host at another release server; the image check uses
	// them. They come from the daemon's environment file, which is root's.
	releaseURLEnv     = "HOMELAB_RELEASE_URL"
	releaseKeyringEnv = "HOMELAB_RELEASE_KEYRING"

	releaseCheckEvery = 2 * time.Hour
	releaseTick       = 10 * time.Minute
	releaseFile       = "image-release.json"
	imageReleaseScope = "image-release:"
	smallFileMax      = 64 << 10
	latestTimeout     = 30 * time.Second
	// downloadReserve stays free on the update folder's file system.
	downloadReserve = 1 << 30
	fileTimeout     = 2 * time.Hour
)

// releaseClient fetches from the release server; a variable for tests.
var releaseClient = &http.Client{Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: time.Minute, TLSHandshakeTimeout: 30 * time.Second,
}}

// downloadRetryDelays are the backoff waits between automatic retries on
// transient download errors (3 retries, 4 attempts total); a variable for tests.
var downloadRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

type httpStatusError struct {
	URL        string
	StatusCode int
	Status     string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("%s: %s", e.URL, e.Status)
}

type checksumError struct {
	File string
}

func (e *checksumError) Error() string {
	return fmt.Sprintf("%s does not match its sum", e.File)
}

type signatureError struct {
	Version string
	Err     error
}

func (e *signatureError) Error() string {
	return fmt.Sprintf("SHA256SUMS of %s is not signed by the release key: %v", e.Version, e.Err)
}

func (e *signatureError) Unwrap() error { return e.Err }

type releaseMetadataError struct {
	msg string
}

func (e *releaseMetadataError) Error() string { return e.msg }

func isTransientHTTPStatus(code int) bool {
	return code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests ||
		(code >= 500 && code <= 599)
}

// isTransientDownloadError reports whether err is a transient network or
// server error worth retrying automatically. Permanent errors (bad signature,
// checksum mismatch, 404/4xx, disk full, TLS cert errors, canceled context)
// return false so they fail immediately.
func isTransientDownloadError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var ce *checksumError
	if errors.As(err, &ce) {
		return false
	}
	var sigErr *signatureError
	if errors.As(err, &sigErr) {
		return false
	}
	var metaErr *releaseMetadataError
	if errors.As(err, &metaErr) {
		return false
	}
	var he *httpStatusError
	if errors.As(err, &he) {
		return isTransientHTTPStatus(he.StatusCode)
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return false
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return false
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) ||
		errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
		return false
	}
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	var hostErr x509.HostnameError
	if errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EHOSTUNREACH) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsTimeout || dnsErr.IsTemporary
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	msg := err.Error()
	if strings.Contains(msg, "stream error:") ||
		strings.Contains(msg, "http2: response body closed") ||
		strings.Contains(msg, "http2: client connection lost") ||
		strings.Contains(msg, "http2: server sent GOAWAY") {
		return true
	}
	return false
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func retryTransient(ctx context.Context, delays []time.Duration, onRetry func(attempt, maxAttempts int, err error, delay time.Duration), fn func() error) (int, error) {
	maxAttempts := 1 + len(delays)
	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil {
			return attempt, nil
		}
		if attempt >= maxAttempts || !isTransientDownloadError(ctx, err) {
			return attempt, err
		}
		delay := delays[attempt-1]
		if onRetry != nil {
			onRetry(attempt, maxAttempts, err, delay)
		}
		if sleepErr := sleepWithContext(ctx, delay); sleepErr != nil {
			return attempt, sleepErr
		}
	}
}

// downloadFailureReason formats a plain-language failure reason for operator
// display without IP addresses or raw Go error text. The raw error is logged
// separately so it remains available under View Logs.
func downloadFailureReason(v string, attempts int, err error, partial bool) string {
	var ce *checksumError
	if errors.As(err, &ce) {
		if v != "" {
			return fmt.Sprintf("Could not verify release %s: %s does not match its sum.", v, ce.File)
		}
		return fmt.Sprintf("%s does not match its sum.", ce.File)
	}
	var sigErr *signatureError
	if errors.As(err, &sigErr) {
		return fmt.Sprintf("SHA256SUMS of %s is not signed by the release key.", sigErr.Version)
	}
	var metaErr *releaseMetadataError
	if errors.As(err, &metaErr) {
		return metaErr.msg
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		if v != "" {
			return fmt.Sprintf("Not enough disk space to download release %s. Free space and retry.", v)
		}
		return "Not enough disk space to download the release. Free space and retry."
	}
	var he *httpStatusError
	if errors.As(err, &he) {
		if he.StatusCode == http.StatusNotFound {
			if v != "" {
				return fmt.Sprintf("Release %s was not found on the release server.", v)
			}
			return "The release was not found on the release server."
		}
		if !isTransientHTTPStatus(he.StatusCode) {
			if v != "" {
				return fmt.Sprintf("The release server rejected downloading release %s (HTTP %d).", v, he.StatusCode)
			}
			return fmt.Sprintf("The release server rejected the request (HTTP %d).", he.StatusCode)
		}
	}
	if partial && v != "" {
		if attempts > 1 {
			return fmt.Sprintf("Could not download release %s after %d attempts. Retry continues where it stopped.", v, attempts)
		}
		return fmt.Sprintf("Could not download release %s. Retry continues where it stopped.", v)
	}
	if attempts > 1 {
		return fmt.Sprintf("Could not reach the release server after %d attempts.", attempts)
	}
	return "Could not reach the release server."
}

// ReleaseCheck is what the host last heard from the release server.
type ReleaseCheck struct {
	Url       string     `json:"url" doc:"Where the host looks for releases."`
	Latest    string     `json:"latest" doc:"The newest release there; empty until a check succeeds."`
	Image     string     `json:"image,omitempty" doc:"The OS Image version the newest Release comes with: its own, or an older one it reuses. Empty when it could not be read."`
	CheckedAt *time.Time `json:"checked_at" doc:"The last check, successful or not; null: not yet."`
	Error     string     `json:"error,omitempty" doc:"Why the last check failed."`
}

// ErrBadVersion reports an invalid release version passed to download.
var ErrBadVersion = errors.New("version: a release version such as 0.7.19")

// releaseState is the release check's file: the check, and the release the
// operator was told about.
type releaseState struct {
	ReleaseCheck
	Notified string `json:"notified,omitempty"`
	// AutoInstallAt is when a staged release installs by itself ("HH:MM";
	// "" never), and AutoTried the version that was started for (boot.go).
	AutoInstallAt     string `json:"auto_install_at,omitempty"`
	AutoTried         string `json:"auto_tried,omitempty"`
	AutoDownloadTried string `json:"auto_download_tried,omitempty"`
}

type imageRelease struct {
	mu     sync.Mutex
	st     releaseState
	loaded bool
}

func releaseURL() string {
	if u := strings.TrimRight(os.Getenv(releaseURLEnv), "/"); u != "" {
		return u
	}
	return defaultReleaseURL
}

func releaseKeys() (openpgp.EntityList, error) {
	key := releaseKey
	if p := os.Getenv(releaseKeyringEnv); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		key = b
	}
	return openpgp.ReadArmoredKeyRing(bytes.NewReader(key))
}

func getSmall(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := releaseClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{URL: url, StatusCode: resp.StatusCode, Status: resp.Status}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, smallFileMax+1))
	if err == nil && len(b) > smallFileMax {
		err = &releaseMetadataError{msg: fmt.Sprintf("Release server file exceeded the %d-byte limit.", smallFileMax)}
	}
	return b, err
}

var releaseVersionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// latestRelease reads the newest version from the server. The query keeps a
// cache from answering with an old one.
func latestRelease(ctx context.Context, base string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, latestTimeout)
	defer cancel()
	b, err := getSmall(ctx, base+"/latest?t="+strconv.FormatInt(time.Now().Unix(), 10))
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if !releaseVersionRE.MatchString(v) {
		return "", &releaseMetadataError{msg: "The release server did not return a valid release version."}
	}
	return v, nil
}

// localNewest is the newest image and core version the host has: running,
// installed (a version that failed its tries included) or staged.
func localNewest() (image, core string) {
	image = bootedVersion()
	for _, v := range parseUKIs(ukiNames(), image) {
		image = maxVersion(image, v.Version)
	}
	for _, v := range versionsIn(imageUpdates, stagedImageRE) {
		image = maxVersion(image, v)
	}
	core = activeCore()
	for _, v := range append(versionsIn(coreExtDir, coreFileRE), versionsIn(filepath.Join(imageUpdates, "core"), coreFileRE)...) {
		core = maxVersion(core, v)
	}
	return image, core
}

func maxVersion(a, b string) string {
	if compareVersions(b, a) > 0 {
		return b
	}
	return a
}

// wantsRelease: release v's core is newer than the host's, or its image
// (image; "" for v) is newer than the host's.
func wantsRelease(v, image string) bool {
	if image == "" {
		image = v
	}
	localImage, localCore := localNewest()
	return compareVersions(image, localImage) > 0 || compareVersions(v, localCore) > 0
}

// sumsOf reads a SHA256SUMS: each file's path in the release and its sum.
func sumsOf(sums []byte) map[string]string {
	files := map[string]string{}
	for _, line := range strings.Split(string(sums), "\n") {
		hash, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		name = strings.TrimPrefix(strings.TrimSpace(name), "*")
		if len(hash) == 64 {
			files[name] = strings.ToLower(hash)
		}
	}
	return files
}

// imageFiles reads the image's files from release v's SHA256SUMS: the UKI,
// the root and its verity, by their path in the release. Anything else
// (the installer) is left out.
func imageFiles(sums []byte, v string) (map[string]string, error) {
	q := regexp.QuoteMeta(v)
	want := regexp.MustCompile(`^homelab_` + q + `\.(efi|root(-verity)?\.[0-9a-fA-F-]+\.raw)$`)
	files := map[string]string{}
	var root, verity bool
	for name, hash := range sumsOf(sums) {
		if want.MatchString(name) {
			files[name] = hash
			root = root || strings.Contains(name, ".root.")
			verity = verity || strings.Contains(name, ".root-verity.")
		}
	}
	if _, efi := files["homelab_"+v+".efi"]; !efi || !root || !verity {
		return nil, fmt.Errorf("SHA256SUMS of %s lacks the UKI, the root or its verity", v)
	}
	return files, nil
}

// coreFile is the core extension's path and sum in release v's SHA256SUMS.
func coreFile(sums []byte, v string) (name, sum string, err error) {
	name = "core/homelab-core_" + v + ".raw"
	sum, ok := sumsOf(sums)[name]
	if !ok {
		return "", "", fmt.Errorf("SHA256SUMS of %s lacks the Live Extension", v)
	}
	return name, sum, nil
}

// signedSums fetches release v's SHA256SUMS and checks it is signed by keys.
func signedSums(ctx context.Context, base, v string, keys openpgp.EntityList) ([]byte, error) {
	sums, err := getSmall(ctx, base+"/"+v+"/SHA256SUMS")
	if err != nil {
		return nil, fmt.Errorf("the release server: %w", err)
	}
	sig, err := getSmall(ctx, base+"/"+v+"/SHA256SUMS.gpg")
	if err != nil {
		return nil, fmt.Errorf("the release server: %w", err)
	}
	if _, err := openpgp.CheckDetachedSignature(keys, bytes.NewReader(sums), bytes.NewReader(sig), nil); err != nil {
		return nil, &signatureError{Version: v, Err: err}
	}
	return sums, nil
}

// releaseImage is the image version release v comes with: the version in
// /<v>/image, checked against v's signed sums, or v when its sums list no
// image file (every release before image reuse).
func releaseImage(ctx context.Context, base, v string, sums []byte) (string, error) {
	sum, ok := sumsOf(sums)["image"]
	if !ok {
		return v, nil
	}
	b, err := getSmall(ctx, base+"/"+v+"/image")
	if err != nil {
		return "", fmt.Errorf("the release server: %w", err)
	}
	if h := sha256.Sum256(b); hex.EncodeToString(h[:]) != sum {
		return "", &checksumError{File: "image"}
	}
	image := strings.TrimSpace(string(b))
	if !releaseVersionRE.MatchString(image) || compareVersions(image, v) > 0 {
		return "", &releaseMetadataError{msg: fmt.Sprintf("release %s names no image of its own or before it: %q", v, image)}
	}
	return image, nil
}

// freeSpace is the room left on dir's file system; a variable for tests.
var freeSpace = func(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil //nolint:unconvert // the fields' types differ by platform
}

// remoteSize asks the server for a file's size; -1 when it does not say.
func remoteSize(ctx context.Context, url string) int64 {
	ctx, cancel := context.WithTimeout(ctx, latestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return -1
	}
	resp, err := releaseClient.Do(req)
	if err != nil {
		return -1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return -1
	}
	return resp.ContentLength
}

// roomFor checks dir's file system has room for the files still to come
// (url to local path) and the reserve. Sizes the server does not give are
// left out.
func roomFor(ctx context.Context, dir string, files map[string]string) error {
	var need int64
	for url, path := range files {
		size := remoteSize(ctx, url)
		if fi, err := os.Stat(path); err == nil {
			size -= fi.Size()
		}
		if size > 0 {
			need += size
		}
	}
	free, err := freeSpace(dir)
	if err != nil {
		return nil // nothing to compare with: the download says if it runs out
	}
	if uint64(need)+downloadReserve > free {
		return fmt.Errorf("not enough room in %s: the download needs %d MB and %d MB must stay free, %d MB are free",
			dir, need>>20, int64(downloadReserve)>>20, free>>20)
	}
	return nil
}

// fetchFile downloads url to path and checks it against its sum, retrying
// transient network and server errors automatically. What an earlier try left
// at path is kept and the rest asked for; a server that does not do ranges
// sends the whole file again. A file that does not match its sum is removed,
// so the next try starts it afresh.
func fetchFile(ctx context.Context, url, path, sum string) (int64, error) {
	n, _, err := fetchFileWithRetry(ctx, url, path, sum, downloadRetryDelays, nil)
	return n, err
}

func fetchFileWithRetry(ctx context.Context, url, path, sum string, delays []time.Duration, onRetry func(attempt, maxAttempts int, err error, delay time.Duration)) (int64, int, error) {
	var total int64
	attempts, err := retryTransient(ctx, delays, onRetry, func() error {
		n, err := fetchFileAttempt(ctx, url, path, sum)
		total = n
		return err
	})
	return total, attempts, err
}

func fetchFileAttempt(ctx context.Context, url, path, sum string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h := sha256.New()
	have, err := io.Copy(h, f)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := releaseClient.Do(req)
	if err != nil {
		return have, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && have > 0:
	case resp.StatusCode == http.StatusOK:
		// The whole file: start over.
		if have > 0 {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return 0, err
			}
			if err := f.Truncate(0); err != nil {
				return 0, err
			}
			h.Reset()
			have = 0
		}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		// Nothing after what is here: the sum says if it is the file.
		resp.Body = http.NoBody
	default:
		return have, &httpStatusError{URL: url, StatusCode: resp.StatusCode, Status: resp.Status}
	}
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	n += have
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		_ = os.Remove(path)
		return n, &checksumError{File: filepath.Base(path)}
	}
	return n, nil
}

func (x *deployRun) downloadDelays() []time.Duration {
	if x.retryDelays != nil {
		return x.retryDelays
	}
	return downloadRetryDelays
}

// ── the work, in the transient unit ──────────────────────────────────────

// download fetches a release's core when it is newer than the host's, and
// its image when that is newer than the host's, and stages them. When
// x.o.Version is set, it downloads that exact version rather than /latest.
func (x *deployRun) download(ctx context.Context) (string, string) {
	x.step(StepVerify)
	base := releaseURL()
	v := strings.TrimSpace(x.o.Version)
	var err error
	delays := x.downloadDelays()
	logRetry := func(what string) func(int, int, error, time.Duration) {
		return func(attempt, maxAttempts int, err error, delay time.Duration) {
			x.logf("%s: attempt %d/%d failed (%v); retrying in %s", what, attempt, maxAttempts, err, delay)
		}
	}
	if v == "" {
		attempts, rerr := retryTransient(ctx, delays, logRetry("latest release"), func() error {
			var lerr error
			v, lerr = latestRelease(ctx, base)
			return lerr
		})
		if rerr != nil {
			if ctx.Err() != nil {
				return DeployInterrupted, errDeployInterrupted
			}
			x.logf("latest release failed after %d attempt(s): %v", attempts, rerr)
			return DeployFailed, downloadFailureReason("", attempts, rerr, false)
		}
	} else if !releaseVersionRE.MatchString(v) {
		return DeployFailed, fmt.Sprintf("invalid release version %q", v)
	}
	x.d.Version = v
	// A release's image is never newer than the release: one no newer than
	// what the host has needs no more reading.
	if !wantsRelease(v, v) {
		if x.o.Version != "" {
			x.unchanged("Up to date: release " + v + " is already on this host")
		} else {
			x.unchanged("Up to date: the newest release is " + v)
		}
		return DeployHealthy, ""
	}
	keys, err := releaseKeys()
	if err != nil {
		return DeployFailed, "the release key: " + err.Error()
	}
	var sums []byte
	if attempts, rerr := retryTransient(ctx, delays, logRetry(v+"/SHA256SUMS"), func() error {
		var serr error
		sums, serr = signedSums(ctx, base, v, keys)
		return serr
	}); rerr != nil {
		if ctx.Err() != nil {
			return DeployInterrupted, errDeployInterrupted
		}
		x.logf("release %s checksums failed after %d attempt(s): %v", v, attempts, rerr)
		return DeployFailed, downloadFailureReason(v, attempts, rerr, false)
	}
	var image string
	if attempts, rerr := retryTransient(ctx, delays, logRetry(v+"/image"), func() error {
		var ierr error
		image, ierr = releaseImage(ctx, base, v, sums)
		return ierr
	}); rerr != nil {
		if ctx.Err() != nil {
			return DeployInterrupted, errDeployInterrupted
		}
		x.logf("release %s image pointer failed after %d attempt(s): %v", v, attempts, rerr)
		return DeployFailed, downloadFailureReason(v, attempts, rerr, false)
	}
	localImage, localCore := localNewest()
	wantImage, wantCore := compareVersions(image, localImage) > 0, compareVersions(v, localCore) > 0
	if !wantImage && !wantCore {
		x.unchanged("Up to date: the newest release is " + v)
		return DeployHealthy, ""
	}

	// What to fetch: a file's path in the download folder, its URL and sum.
	type remote struct{ url, sum string }
	files := map[string]remote{}
	if wantCore {
		name, sum, err := coreFile(sums, v)
		if err != nil {
			return DeployFailed, err.Error()
		}
		files[name] = remote{base + "/" + v + "/" + name, sum}
	}
	if wantImage {
		isums := sums
		if image != v {
			if attempts, rerr := retryTransient(ctx, delays, logRetry(image+"/SHA256SUMS"), func() error {
				var serr error
				isums, serr = signedSums(ctx, base, image, keys)
				return serr
			}); rerr != nil {
				if ctx.Err() != nil {
					return DeployInterrupted, errDeployInterrupted
				}
				x.logf("image %s checksums failed after %d attempt(s): %v", image, attempts, rerr)
				return DeployFailed, downloadFailureReason(image, attempts, rerr, false)
			}
		}
		ifiles, err := imageFiles(isums, image)
		if err != nil {
			return DeployFailed, err.Error()
		}
		for name, sum := range ifiles {
			files[name] = remote{base + "/" + image + "/" + name, sum}
		}
		if image != v {
			x.logf("release %s comes with image %s", v, image)
		}
	}

	x.step(StepDownload)
	// In the update folder: on its file system, so staging is a rename. A
	// version's folder stays when its download stops, for the next try;
	// another version's is of no use any more.
	all := filepath.Join(imageUpdates, ".download")
	tmp := filepath.Join(all, v)
	if entries, err := os.ReadDir(all); err == nil {
		for _, e := range entries {
			if e.Name() != v {
				_ = os.RemoveAll(filepath.Join(all, e.Name()))
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(tmp, "core"), 0o755); err != nil {
		return DeployFailed, err.Error()
	}
	names := make([]string, 0, len(files))
	local := map[string]string{}
	for name, f := range files {
		names = append(names, name)
		local[f.url] = filepath.Join(tmp, filepath.FromSlash(name))
	}
	slices.Sort(names)
	if err := roomFor(ctx, imageUpdates, local); err != nil {
		return DeployFailed, "downloading " + v + ": " + err.Error()
	}
	for _, name := range names {
		f := files[name]
		n, attempts, err := fetchFileWithRetry(ctx, f.url, local[f.url], f.sum, delays, logRetry(name))
		if err != nil {
			if ctx.Err() != nil {
				x.logf("%s: download canceled", name)
				return DeployInterrupted, errDeployInterrupted
			}
			x.logf("%s: download failed after %d attempt(s): %v", name, attempts, err)
			return DeployFailed, downloadFailureReason(v, attempts, err, true)
		}
		x.logf("%s: %d MB, sum checked", name, n>>20)
	}

	x.step(StepPrepare)
	stageImage, stageCore := "", ""
	if wantImage {
		stageImage = image
	}
	if wantCore {
		stageCore = v
	}
	if err := stageWith(tmp, stageImage, stageCore, moveFile); err != nil {
		return DeployFailed, "staging the update: " + err.Error()
	}
	_ = os.RemoveAll(all)
	x.phase("Downloaded " + v)
	return DeployHealthy, ""
}

// ── daemon side ─────────────────────────────────────────────────────────

func (m *Module) releasePath() string { return filepath.Join(m.dir, releaseFile) }

// releaseState reads the state; the caller holds m.rel.mu.
func (m *Module) releaseStateLocked() releaseState {
	if !m.rel.loaded {
		m.rel.loaded = true
		if b, err := os.ReadFile(m.releasePath()); err == nil {
			if err := json.Unmarshal(b, &m.rel.st); err != nil {
				log.Warn("could not read the release check", "error", err)
			}
		}
	}
	return m.rel.st
}

func (m *Module) saveReleaseLocked(st releaseState) {
	m.rel.st = st
	b, err := json.Marshal(st)
	if err == nil {
		tmp := m.releasePath() + ".tmp"
		if err = os.WriteFile(tmp, b, 0o640); err == nil {
			err = os.Rename(tmp, m.releasePath())
		}
	}
	if err != nil {
		log.Warn("could not save the release check", "error", err)
	}
}

// Release is the last release check.
func (m *Module) Release() ReleaseCheck {
	m.rel.mu.Lock()
	defer m.rel.mu.Unlock()
	c := m.releaseStateLocked().ReleaseCheck
	c.Url = releaseURL()
	return c
}

// CheckRelease asks the release server for its newest release and records
// the answer. A failed check keeps the release seen before.
func (m *Module) CheckRelease(ctx context.Context) ReleaseCheck {
	base := releaseURL()
	v, err := latestRelease(ctx, base)
	now := m.now()
	image := ""
	if err == nil {
		image = readReleaseImage(ctx, base, v)
	}
	m.rel.mu.Lock()
	st := m.releaseStateLocked()
	st.Url, st.CheckedAt, st.Error = base, &now, ""
	if err != nil {
		st.Error = err.Error()
		log.Warn("release check failed", "error", err)
	} else {
		st.Latest, st.Image = v, image
	}
	m.saveReleaseLocked(st)
	out := st.ReleaseCheck
	m.rel.mu.Unlock()
	if err == nil {
		m.refreshChangelog(ctx, base, latestTimeout)
	}
	return out
}

// readReleaseImage is the image release v comes with, from its signed sums;
// "" when they cannot be read, which a download reads again.
func readReleaseImage(ctx context.Context, base, v string) string {
	ctx, cancel := context.WithTimeout(ctx, latestTimeout)
	defer cancel()
	keys, err := releaseKeys()
	if err == nil {
		var sums []byte
		if sums, err = signedSums(ctx, base, v, keys); err == nil {
			var image string
			if image, err = releaseImage(ctx, base, v, sums); err == nil {
				return image
			}
		}
	}
	log.Warn("the newest release's image could not be read", "version", v, "error", err)
	return ""
}

// CheckReleaseStatus asks the release server for its newest Release without
// downloading or staging anything, and returns the updated ImageStatus.
func (m *Module) CheckReleaseStatus(ctx context.Context) (ImageStatus, error) {
	if !m.image {
		return ImageStatus{}, ErrNotImageHost
	}
	m.CheckRelease(ctx)
	return m.ImageStatus(ctx)
}

// DownloadRelease checks for a newer release and starts its download; when the
// host is already up to date (or the check fails), it records the result
// immediately without starting a background unit.
func (m *Module) DownloadRelease(ctx context.Context) (CoreDeploy, error) {
	return m.DownloadReleaseVersion(ctx, "")
}

// DownloadReleaseVersion downloads and stages a release. When version is
// empty, it checks /latest first; when version is set, it downloads and stages
// that exact release version without consulting /latest.
func (m *Module) DownloadReleaseVersion(ctx context.Context, version string) (CoreDeploy, error) {
	if !m.image {
		return CoreDeploy{}, ErrNotImageHost
	}
	version = strings.TrimSpace(version)
	if version != "" {
		if !releaseVersionRE.MatchString(version) {
			return CoreDeploy{}, ErrBadVersion
		}
		if !wantsRelease(version, version) {
			return m.recordInstant(ctx, KindDownload, version, "Up to date: release "+version+" is already on this host", DeployHealthy, "")
		}
		if m.jobsService() != nil {
			return m.enqueueDeployJob(ctx, KindDownload, "", version, false, nil, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
		}
		return m.start(ctx, KindDownload, "--version", version)
	}
	c := m.CheckRelease(ctx)
	if c.Error != "" {
		return m.recordInstant(ctx, KindDownload, "", "Check failed", DeployFailed, "Could not reach the release server.")
	}
	if !wantsRelease(c.Latest, c.Image) {
		return m.recordInstant(ctx, KindDownload, c.Latest, "Up to date: the newest release is "+c.Latest, DeployHealthy, "")
	}
	if m.jobsService() != nil {
		return m.enqueueDeployJob(ctx, KindDownload, "", "", false, nil, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
	}
	return m.start(ctx, KindDownload)
}

func (m *Module) imageReleaseLoop(ctx context.Context) {
	// What the boot check left is told at once: after a boot that failed
	// it, the daemon starts when the operator has repaired it.
	m.notifyBoot(ctx)
	m.notifyFinishedDeploys(ctx)
	t := time.NewTimer(releaseDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.releaseTick(ctx)
			t.Reset(releaseTick)
		}
	}
}

// releaseTick checks the release server every two hours. Scheduled checks stay
// separate from downloads: when automatic updates are off, nothing is
// downloaded or staged until the operator asks. When automatic updates are on,
// newer releases are downloaded and staged, then installed at AutoInstallAt.
func (m *Module) releaseTick(ctx context.Context) {
	c := m.Release()
	checked := false
	if c.CheckedAt == nil || m.now().Sub(*c.CheckedAt) >= releaseCheckEvery {
		c = m.CheckRelease(ctx)
		checked = true
	}
	if autoAt := m.autoInstallAt(); autoAt != "" && c.Error == "" && c.Latest != "" && wantsRelease(c.Latest, c.Image) {
		shouldDownload := checked
		if !shouldDownload && inWindow(m.now(), autoAt, autoInstallWindow) {
			m.rel.mu.Lock()
			st := m.releaseStateLocked()
			if st.AutoDownloadTried != c.Latest {
				st.AutoDownloadTried = c.Latest
				m.saveReleaseLocked(st)
				shouldDownload = true
			}
			m.rel.mu.Unlock()
		}
		if shouldDownload {
			var err error
			if m.jobsService() != nil {
				_, err = m.enqueueDeployJob(ctx, KindDownload, "", "", false, nil, jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "release-download"})
			} else {
				_, err = m.start(ctx, KindDownload)
			}
			if err != nil && !errors.Is(err, ErrDeployRunning) {
				log.Warn("could not start the release download", "error", err)
			}
		}
	}
	m.notifyFinishedDeploys(ctx)
	m.notifyImageRelease(ctx)
	m.notifyBoot(ctx)
	m.autoInstall(ctx)
}

// notifyImageRelease tells the operator once that a release is downloaded
// and ready to install, and clears the marker once nothing of it waits.
// A release with a newer image needs a reboot; one that reuses the image
// the host runs needs none.
func (m *Module) notifyImageRelease(ctx context.Context) {
	if m.notify == nil {
		return
	}
	m.rel.mu.Lock()
	defer m.rel.mu.Unlock()
	st := m.releaseStateLocked()
	booted := bootedVersion()
	image := st.Image
	if image == "" {
		image = st.Latest
	}
	reboot := st.Latest != "" && compareVersions(image, booted) > 0 &&
		slices.Contains(versionsIn(imageUpdates, stagedImageRE), image)
	coreOnly := st.Latest != "" && !reboot && compareVersions(image, booted) <= 0 && compareVersions(st.Latest, activeCore()) > 0 &&
		slices.Contains(versionsIn(filepath.Join(imageUpdates, "core"), coreFileRE), st.Latest)
	switch {
	case st.Notified != "" && !reboot && !coreOnly:
		st.Notified = ""
	case (reboot || coreOnly) && st.Latest != st.Notified:
		body := "Downloaded and verified. Install from Settings > Updates. Activates at the next reboot."
		rebootField := "true"
		if coreOnly {
			body = "Downloaded and verified. Install from Settings > Updates. No reboot required."
			rebootField = "false"
		}
		if _, err := m.notify.Send(ctx, notifications.Message{
			Severity: notifications.Info,
			Key:      imageReleaseScope + st.Latest,
			Title:    "Release " + st.Latest + " ready to install",
			Body:     body,
			Path:     "/settings/updates",
			Event:    "core.available",
			Code:     notifications.CodeReleaseReady,
			Fields:   notifications.Fields{"version": st.Latest, "reboot": rebootField},
		}); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
			log.Warn("release notification not sent", "error", err)
		}
		st.Notified = st.Latest
	default:
		return
	}
	m.saveReleaseLocked(st)
}
