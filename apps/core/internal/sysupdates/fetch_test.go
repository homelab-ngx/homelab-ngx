package sysupdates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/notifications"
)

// testRelease is a release server: version v's update files, the
// installer, a SHA256SUMS over all of them signed with key, and /latest.
type testRelease struct {
	srv   *httptest.Server
	files map[string][]byte
	mu    sync.Mutex
	got   []string
}

// newTestRelease serves release v in the layout from before image reuse:
// its own image and no image file.
func newTestRelease(t *testing.T, key *openpgp.Entity, v string) *testRelease {
	t.Helper()
	r := &testRelease{files: map[string][]byte{}}
	r.add(t, key, v, "")
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(req.URL.Path, "/")
		r.mu.Lock()
		r.got = append(r.got, name)
		b, ok := r.files[name]
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(r.srv.Close)
	t.Setenv(releaseURLEnv, r.srv.URL)
	return r
}

// add publishes release v and names it the latest. image is the image it
// comes with: "" for its own without an image file (the layout before image
// reuse), v for its own named in an image file, another version for a
// release that reuses that one's image and holds only its core.
func (r *testRelease) add(t *testing.T, key *openpgp.Entity, v, image string) {
	t.Helper()
	files := map[string][]byte{"core/homelab-core_" + v + ".raw": []byte("core " + v)}
	if image == "" || image == v {
		files["homelab_"+v+".efi"] = []byte("uki " + v)
		files["homelab_"+v+".root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw"] = []byte("root " + v)
		files["homelab_"+v+".root-verity.2c7357ed-ebd2-46d9-aec1-23d437ec2bf5.raw"] = []byte("verity " + v)
		files["homelab_"+v+".raw"] = []byte("installer " + v)
	}
	if image != "" {
		files["image"] = []byte(image + "\n")
	}
	var sums strings.Builder
	r.mu.Lock()
	for name, b := range files {
		r.files[v+"/"+name] = b
		h := sha256.Sum256(b)
		sums.WriteString(hex.EncodeToString(h[:]) + "  " + name + "\n")
	}
	r.files["latest"] = []byte(v + "\n")
	r.mu.Unlock()
	r.sign(t, key, v, sums.String())
}

func (r *testRelease) sign(t *testing.T, key *openpgp.Entity, v, sums string) {
	t.Helper()
	var sig bytes.Buffer
	if err := openpgp.DetachSign(&sig, key, strings.NewReader(sums), nil); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files[v+"/SHA256SUMS"] = []byte(sums)
	r.files[v+"/SHA256SUMS.gpg"] = sig.Bytes()
}

func (r *testRelease) fetched(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.got, name)
}

// testKey makes a signing key and points the host's release keyring at it.
func testKey(t *testing.T) *openpgp.Entity {
	t.Helper()
	e, err := openpgp.NewEntity("release test", "", "release@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	p := filepath.Join(t.TempDir(), "release.asc")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(releaseKeyringEnv, p)
	return e
}

func downloadRun(t *testing.T) *deployRun {
	t.Helper()
	return &deployRun{
		o:           RunOptions{ID: 1, Kind: KindDownload},
		st:          deployStore{path: filepath.Join(t.TempDir(), deployFile)},
		retryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		now:         time.Now,
	}
}

func staged(t *testing.T) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(imageUpdates, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(imageUpdates, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(out)
	return out
}

func TestDownloadStagesASignedRelease(t *testing.T) {
	imageHost(t, "0.0.202611181531")
	rel := newTestRelease(t, testKey(t), "0.1.0")
	x := downloadRun(t)
	if res, why := x.download(context.Background()); res != DeployHealthy {
		t.Fatalf("download: %s: %s", res, why)
	}
	want := []string{
		"core/homelab-core_0.1.0.raw",
		"homelab_0.1.0.efi",
		"homelab_0.1.0.root-verity.2c7357ed-ebd2-46d9-aec1-23d437ec2bf5.raw",
		"homelab_0.1.0.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw",
	}
	if got := staged(t); !slices.Equal(got, want) {
		t.Fatalf("staged %v, want %v", got, want)
	}
	if rel.fetched("0.1.0/homelab_0.1.0.raw") {
		t.Error("the installer was downloaded")
	}
	if x.d.Version != "0.1.0" || x.d.Phase != "Downloaded 0.1.0" {
		t.Errorf("record = %+v", x.d)
	}
	// Staged, it is not downloaded again.
	x = downloadRun(t)
	if res, _ := x.download(context.Background()); res != DeployHealthy || !strings.HasPrefix(x.d.Phase, "Up to date") {
		t.Fatalf("again: %s %q", res, x.d.Phase)
	}
}

func TestDownloadRefusesWhatTheKeyDidNotSign(t *testing.T) {
	ctx := context.Background()
	t.Run("another key", func(t *testing.T) {
		imageHost(t, "0.0.1")
		other, _ := openpgp.NewEntity("someone else", "", "x@example.com", nil)
		testKey(t)
		newTestRelease(t, other, "0.1.0")
		if res, why := downloadRun(t).download(ctx); res != DeployFailed || !strings.Contains(why, "not signed by the release key") {
			t.Fatalf("%s: %s", res, why)
		}
		if got := staged(t); len(got) != 0 {
			t.Fatalf("staged %v", got)
		}
	})
	t.Run("sums changed after signing", func(t *testing.T) {
		imageHost(t, "0.0.1")
		rel := newTestRelease(t, testKey(t), "0.1.0")
		rel.mu.Lock()
		rel.files["0.1.0/SHA256SUMS"] = append(rel.files["0.1.0/SHA256SUMS"], []byte("0000000000000000000000000000000000000000000000000000000000000000  homelab_0.1.0.efi\n")...)
		rel.mu.Unlock()
		if res, why := downloadRun(t).download(ctx); res != DeployFailed || !strings.Contains(why, "not signed") {
			t.Fatalf("%s: %s", res, why)
		}
	})
	t.Run("a file that does not match its sum", func(t *testing.T) {
		imageHost(t, "0.0.1")
		rel := newTestRelease(t, testKey(t), "0.1.0")
		rel.mu.Lock()
		rel.files["0.1.0/core/homelab-core_0.1.0.raw"] = []byte("tampered")
		rel.mu.Unlock()
		if res, why := downloadRun(t).download(ctx); res != DeployFailed || !strings.Contains(why, "does not match its sum") {
			t.Fatalf("%s: %s", res, why)
		}
		if got := staged(t); len(got) != 0 {
			t.Fatalf("staged %v", got)
		}
	})
}

func TestDownloadSkipsWhatIsNotNewer(t *testing.T) {
	// A build of main after 0.1.0 sorts above it.
	imageHost(t, "0.1.0.202611190130")
	useCore(t, "0.1.0.202611190130")
	rel := newTestRelease(t, testKey(t), "0.1.0")
	x := downloadRun(t)
	if res, _ := x.download(context.Background()); res != DeployHealthy || !strings.HasPrefix(x.d.Phase, "Up to date") {
		t.Fatalf("%s %q", res, x.d.Phase)
	}
	if rel.fetched("0.1.0/SHA256SUMS") {
		t.Error("fetched the sums of an older release")
	}
}

func TestDownloadWithoutAServer(t *testing.T) {
	imageHost(t, "0.0.1")
	t.Setenv(releaseURLEnv, "http://127.0.0.1:1")
	if res, why := downloadRun(t).download(context.Background()); res != DeployFailed || !strings.Contains(why, "release server") {
		t.Fatalf("%s: %s", res, why)
	}
}

func TestTheEmbeddedReleaseKeyReads(t *testing.T) {
	t.Setenv(releaseKeyringEnv, "")
	keys, err := releaseKeys()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %d: %v", len(keys), err)
	}
	if fp := strings.ToUpper(hex.EncodeToString(keys[0].PrimaryKey.Fingerprint)); fp != "74BE38EB9E1F070C2AF87E4481D74B7E90B6ADB0" {
		t.Fatalf("primary %s", fp)
	}
}

type countingNotifier struct {
	calls [][]notifications.Problem
	sent  []notifications.Message
}

func (c *countingNotifier) Send(_ context.Context, m notifications.Message) (string, error) {
	c.sent = append(c.sent, m)
	return "", nil
}

func (c *countingNotifier) Reconcile(_ context.Context, scope string, current []notifications.Problem) (notifications.Result, error) {
	c.calls = append(c.calls, current)
	return notifications.Result{}, nil
}

func TestAStagedReleaseIsNotifiedOnce(t *testing.T) {
	root := imageHost(t, "0.0.1")
	newTestRelease(t, testKey(t), "0.1.0")
	n := &countingNotifier{}
	m := &Module{dir: filepath.Join(root, "state"), image: true, now: time.Now, notify: n}
	_ = os.MkdirAll(filepath.Join(root, "state"), 0o755)
	ctx := context.Background()

	if c := m.CheckRelease(ctx); c.Latest != "0.1.0" || c.Error != "" || c.CheckedAt == nil {
		t.Fatalf("check = %+v", c)
	}
	m.notifyImageRelease(ctx) // not downloaded yet
	if len(n.calls) != 0 || len(n.sent) != 0 {
		t.Fatalf("notified before the download: calls=%+v sent=%+v", n.calls, n.sent)
	}
	if res, why := downloadRun(t).download(ctx); res != DeployHealthy {
		t.Fatalf("download: %s", why)
	}
	m.notifyImageRelease(ctx)
	m.notifyImageRelease(ctx)
	// A new daemon (after a core update) remembers it told.
	m2 := &Module{dir: m.dir, image: true, now: time.Now, notify: n}
	m2.notifyImageRelease(ctx)
	if len(n.calls) != 0 {
		t.Fatalf("Reconcile called: %+v", n.calls)
	}
	if len(n.sent) != 1 || n.sent[0].Severity != notifications.Info || n.sent[0].Key != "image-release:0.1.0" ||
		n.sent[0].Event != "core.available" || n.sent[0].Path != "/settings/updates" {
		t.Fatalf("sent = %+v", n.sent)
	}
	// Once the host runs it (the image, and the core its first boot
	// applies), the marker clears without emitting a resolved message.
	_ = os.WriteFile(osRelease, []byte("IMAGE_ID=homelab\nIMAGE_VERSION=0.1.0\n"), 0o644)
	useCore(t, "0.1.0")
	m2.notifyImageRelease(ctx)
	m2.notifyImageRelease(ctx)
	if len(n.calls) != 0 || len(n.sent) != 1 {
		t.Fatalf("after running: calls=%+v sent=%+v", n.calls, n.sent)
	}
	m2.rel.mu.Lock()
	notified := m2.releaseStateLocked().Notified
	m2.rel.mu.Unlock()
	if notified != "" {
		t.Fatalf("notified marker = %q, want empty", notified)
	}
}

func TestReleaseFilesNeedTheWholeImage(t *testing.T) {
	t.Parallel()
	sums := strings.Repeat("a", 64) + "  homelab_1.0.0.efi\n" + strings.Repeat("b", 64) + " *core/homelab-core_1.0.0.raw\n"
	if _, err := imageFiles([]byte(sums), "1.0.0"); err == nil {
		t.Fatal("no root: want an error")
	}
	if name, sum, err := coreFile([]byte(sums), "1.0.0"); err != nil || name != "core/homelab-core_1.0.0.raw" || sum != strings.Repeat("b", 64) {
		t.Fatalf("core %s %s: %v", name, sum, err)
	}
	if _, _, err := coreFile([]byte(sums), "1.0.1"); err == nil {
		t.Fatal("another version's core: want an error")
	}
	sums += strings.Repeat("c", 64) + "  homelab_1.0.0.root.ab-12.raw\n" + strings.Repeat("d", 64) + "  homelab_1.0.0.root-verity.cd-34.raw\n" +
		strings.Repeat("e", 64) + "  ../../etc/passwd\n" + strings.Repeat("f", 64) + "  homelab_1.0.0.raw\n"
	files, err := imageFiles([]byte(sums), "1.0.0")
	if err != nil || len(files) != 3 {
		t.Fatalf("files %v: %v", files, err)
	}
}

// A release that reuses the host's image: only its core is downloaded and
// staged, and no image file of any release is fetched.
func TestDownloadACoreOnlyRelease(t *testing.T) {
	imageHost(t, "0.2.0")
	useCore(t, "0.2.0")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.2.0")
	rel.add(t, key, "0.2.1", "0.2.0")
	x := downloadRun(t)
	if res, why := x.download(context.Background()); res != DeployHealthy {
		t.Fatalf("download: %s: %s", res, why)
	}
	if got, want := staged(t), []string{"core/homelab-core_0.2.1.raw"}; !slices.Equal(got, want) {
		t.Fatalf("staged %v, want %v", got, want)
	}
	if x.d.Version != "0.2.1" || x.d.Phase != "Downloaded 0.2.1" {
		t.Errorf("record = %+v", x.d)
	}
	for _, f := range []string{"0.2.0/SHA256SUMS", "0.2.0/homelab_0.2.0.efi"} {
		if rel.fetched(f) {
			t.Errorf("fetched %s for a release whose image the host runs", f)
		}
	}
	// Staged, it is up to date.
	x = downloadRun(t)
	if res, _ := x.download(context.Background()); res != DeployHealthy || !strings.HasPrefix(x.d.Phase, "Up to date") {
		t.Fatalf("again: %s %q", res, x.d.Phase)
	}
}

// A host that skipped releases gets the newest core and, from its own
// release, the newer image the newest release names, in one download.
func TestDownloadSkipsToACoreOnlyReleaseWithANewerImage(t *testing.T) {
	imageHost(t, "0.1.0")
	useCore(t, "0.1.0")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.1.0")
	rel.add(t, key, "0.2.0", "0.2.0")
	rel.add(t, key, "0.2.1", "0.2.0")
	rel.add(t, key, "0.2.2", "0.2.0")
	x := downloadRun(t)
	if res, why := x.download(context.Background()); res != DeployHealthy {
		t.Fatalf("download: %s: %s", res, why)
	}
	want := []string{
		"core/homelab-core_0.2.2.raw",
		"homelab_0.2.0.efi",
		"homelab_0.2.0.root-verity.2c7357ed-ebd2-46d9-aec1-23d437ec2bf5.raw",
		"homelab_0.2.0.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw",
	}
	if got := staged(t); !slices.Equal(got, want) {
		t.Fatalf("staged %v, want %v", got, want)
	}
	if rel.fetched("0.2.0/core/homelab-core_0.2.0.raw") || rel.fetched("0.2.0/homelab_0.2.0.raw") || rel.fetched("0.2.1/SHA256SUMS") {
		t.Error("fetched more than the newest core and its image")
	}
	m := &Module{image: true, now: time.Now}
	if st, err := m.ImageStatus(context.Background()); err != nil || !slices.Equal(st.Available, []string{"0.2.0"}) ||
		!slices.Equal(st.Core.Available, []string{"0.2.2"}) {
		t.Fatalf("status = %+v %v", st, err)
	}
}

// The image a release names is checked against its own signed sums, and
// so is the image release it points at.
func TestDownloadChecksTheImagePointer(t *testing.T) {
	ctx := context.Background()
	t.Run("an image file that does not match its sum", func(t *testing.T) {
		imageHost(t, "0.1.0")
		key := testKey(t)
		rel := newTestRelease(t, key, "0.2.0")
		rel.add(t, key, "0.2.1", "0.2.0")
		rel.mu.Lock()
		rel.files["0.2.1/image"] = []byte("0.1.0\n")
		rel.mu.Unlock()
		if res, why := downloadRun(t).download(ctx); res != DeployFailed || !strings.Contains(why, "does not match its sum") {
			t.Fatalf("%s: %s", res, why)
		}
		if got := staged(t); len(got) != 0 {
			t.Fatalf("staged %v", got)
		}
	})
	t.Run("an image newer than the release", func(t *testing.T) {
		imageHost(t, "0.1.0")
		key := testKey(t)
		rel := newTestRelease(t, key, "0.2.0")
		rel.add(t, key, "0.2.1", "0.3.0")
		if res, why := downloadRun(t).download(ctx); res != DeployFailed || !strings.Contains(why, "names no image of its own or before it") {
			t.Fatalf("%s: %s", res, why)
		}
	})
	t.Run("an image release not signed by the key", func(t *testing.T) {
		imageHost(t, "0.1.0")
		key := testKey(t)
		other, _ := openpgp.NewEntity("someone else", "", "x@example.com", nil)
		rel := newTestRelease(t, other, "0.2.0")
		rel.add(t, key, "0.2.1", "0.2.0")
		if res, why := downloadRun(t).download(ctx); res != DeployFailed || !strings.Contains(why, "SHA256SUMS of 0.2.0 is not signed") {
			t.Fatalf("%s: %s", res, why)
		}
		if got := staged(t); len(got) != 0 {
			t.Fatalf("staged %v", got)
		}
	})
}

// The release check records the image the newest release comes with, and a
// release whose image and core the host has is not downloaded.
func TestTheReleaseCheckReadsTheImage(t *testing.T) {
	root := imageHost(t, "0.2.0")
	useCore(t, "0.2.1")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.2.0")
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	m := &Module{dir: stateDir, image: true, now: time.Now}
	if c := m.CheckRelease(context.Background()); c.Latest != "0.2.0" || c.Image != "0.2.0" {
		t.Fatalf("an old-layout release: %+v", c)
	}
	rel.add(t, key, "0.2.1", "0.2.0")
	c := m.CheckRelease(context.Background())
	if c.Latest != "0.2.1" || c.Image != "0.2.0" || c.Error != "" {
		t.Fatalf("a core-only release: %+v", c)
	}
	if wantsRelease(c.Latest, c.Image) {
		t.Fatal("wants a release whose core and image the host has")
	}
	if st, err := m.ImageStatus(context.Background()); err != nil || st.Release.Image != "0.2.0" {
		t.Fatalf("status = %+v %v", st.Release, err)
	}
}

func TestDownloadReleaseIsInstantWhenUpToDate(t *testing.T) {
	root := imageHost(t, "0.4.6")
	useCore(t, "0.4.6")
	newTestRelease(t, testKey(t), "0.4.6")
	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active").FailCode(3, "inactive")
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	m := &Module{dir: stateDir, image: true, r: f, now: time.Now}
	m.useJobs(newQueue(t))

	d, err := m.DownloadRelease(context.Background())
	if err != nil {
		t.Fatalf("DownloadRelease: %v", err)
	}
	if d.Result != DeployHealthy || d.FinishedAt == nil || !strings.HasPrefix(d.Phase, "Up to date") {
		t.Fatalf("deploy = %+v", d)
	}
	if len(f.CallsMatching("systemd-run")) != 0 {
		t.Fatal("systemd-run should not be invoked when already up to date")
	}
}

// A release that reuses the image the host runs is told as needing no
// reboot, and done once its core is in use.
func TestACoreOnlyReleaseIsNotifiedWithoutAReboot(t *testing.T) {
	root := imageHost(t, "0.2.0")
	useCore(t, "0.2.0")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.2.0")
	rel.add(t, key, "0.2.1", "0.2.0")
	n := &countingNotifier{}
	m := &Module{dir: filepath.Join(root, "state"), image: true, now: time.Now, notify: n}
	_ = os.MkdirAll(m.dir, 0o755)
	ctx := context.Background()
	m.CheckRelease(ctx)
	if res, why := downloadRun(t).download(ctx); res != DeployHealthy {
		t.Fatalf("download: %s", why)
	}
	m.notifyImageRelease(ctx)
	m.notifyImageRelease(ctx)
	if len(n.sent) != 1 || n.sent[0].Key != "image-release:0.2.1" || !strings.Contains(n.sent[0].Body, "No reboot required") || n.sent[0].Fields["reboot"] != "false" {
		t.Fatalf("sent = %+v", n.sent)
	}
	useCore(t, "0.2.1")
	m.notifyImageRelease(ctx)
	m.rel.mu.Lock()
	notified := m.releaseStateLocked().Notified
	m.rel.mu.Unlock()
	if notified != "" || len(n.sent) != 1 {
		t.Fatalf("after the core update: marker %q, sent %d", notified, len(n.sent))
	}
}

func newSysupdatesAPI(m *Module) http.Handler {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "0"))
	NewHTTP(m).Register(httpx.APIs{Operator: api})
	return mux
}

func TestCheckWithoutDownload(t *testing.T) {
	root := imageHost(t, "0.7.12")
	useCore(t, "0.7.18")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.7.12")
	rel.add(t, key, "0.7.19", "0.7.19")
	rel.mu.Lock()
	rel.files["changelog.json"] = []byte(`{"releases":[{"version":"0.7.19","changes":[{"area":"dashboard","text":"separate check from download"}]}]}`)
	rel.mu.Unlock()

	f := cmdrunnertest.NewFake()
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	m := &Module{dir: stateDir, image: true, r: f, now: time.Now}
	m.useJobs(newQueue(t))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/system-updates/image/check", nil)
	newSysupdatesAPI(m).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /system-updates/image/check = %d: %s", rec.Code, rec.Body.String())
	}
	var st ImageStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if st.Release.Latest != "0.7.19" || st.Release.Image != "0.7.19" || st.Release.Error != "" || st.Release.CheckedAt == nil {
		t.Fatalf("release = %+v", st.Release)
	}
	if len(st.Available) != 0 || len(st.Core.Available) != 0 || len(staged(t)) != 0 {
		t.Fatalf("check staged files: avail=%v core=%v disk=%v", st.Available, st.Core.Available, staged(t))
	}
	if len(f.CallsMatching("systemd-run")) != 0 {
		t.Fatalf("check should not start systemd-run")
	}
	if rel.fetched("0.7.19/core/homelab-core_0.7.19.raw") || rel.fetched("0.7.19/homelab_0.7.19.efi") {
		t.Fatalf("check downloaded release payload files: %v", rel.got)
	}
	if cl := m.Changelog(context.Background()); len(cl.Releases) != 1 || cl.Releases[0].Version != "0.7.19" {
		t.Fatalf("changelog not refreshed on check: %+v", cl)
	}
}

func TestScheduledCheckAutoUpdatesOffDoesNotDownload(t *testing.T) {
	root := imageHost(t, "0.7.12")
	useCore(t, "0.7.18")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.7.12")
	rel.add(t, key, "0.7.19", "0.7.19")

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).Reply("inactive\n")
	f.On("systemd-run").Reply("")
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	m := &Module{dir: stateDir, image: true, r: f, now: func() time.Time { return now }}
	m.useJobs(newQueue(t))
	ctx := context.Background()

	// First tick checks and records the new release, but downloads nothing because auto-updates are off.
	m.releaseTick(ctx)
	if got := m.Release(); got.Latest != "0.7.19" || got.Error != "" || got.CheckedAt == nil {
		t.Fatalf("after first tick: %+v", got)
	}
	if len(f.CallsMatching("systemd-run")) != 0 || len(staged(t)) != 0 {
		t.Fatalf("auto-updates off should not download: calls=%d staged=%v", len(f.CallsMatching("systemd-run")), staged(t))
	}

	// Before 2 hours elapse, releaseTick does not re-check.
	rel.add(t, key, "0.7.20", "0.7.20")
	now = now.Add(releaseCheckEvery - time.Minute)
	m.releaseTick(ctx)
	if got := m.Release(); got.Latest != "0.7.19" {
		t.Fatalf("checked before 2h interval: %+v", got)
	}

	// At 2 hours, releaseTick checks again and still downloads nothing.
	now = now.Add(time.Minute)
	m.releaseTick(ctx)
	if got := m.Release(); got.Latest != "0.7.20" {
		t.Fatalf("did not re-check at 2h interval: %+v", got)
	}
	if len(f.CallsMatching("systemd-run")) != 0 || len(staged(t)) != 0 {
		t.Fatalf("auto-updates off should still not download after 2h check")
	}
}

func TestScheduledCheckAutoUpdatesOnDownloadsAndInstalls(t *testing.T) {
	root := imageHost(t, "0.7.12")
	useCore(t, "0.7.18")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.7.12")
	rel.add(t, key, "0.7.19", "0.7.19")

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).Reply("inactive\n")
	f.On("systemd-run").Reply("")
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	now := newClock(time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local))
	m := &Module{dir: stateDir, image: true, r: f, now: now.get, deployPollEvery: time.Millisecond}
	m.useJobs(newQueue(t))
	ctx := context.Background()

	if _, err := m.SetAutoInstall(ctx, "03:30"); err != nil {
		t.Fatalf("SetAutoInstall: %v", err)
	}
	m.releaseTick(ctx)
	calls := f.CallsMatching("systemd-run")
	if len(calls) != 1 || !strings.Contains(strings.Join(calls[0].Args, " "), "--kind download") {
		t.Fatalf("auto-updates on did not start download: %+v", calls)
	}

	// Once downloaded and staged, autoInstall runs during the 03:30 window.
	if res, why := downloadRun(t).download(ctx); res != DeployHealthy {
		t.Fatalf("download: %s: %s", res, why)
	}
	now.set(time.Date(2026, 12, 16, 3, 35, 0, 0, time.Local))
	// The fake unit never wrote a result; the download's job ends all the same.
	list, err := m.jobs.List(ctx, jobs.ListOptions{})
	if err != nil || len(list.Jobs) != 1 {
		t.Fatalf("jobs = %+v, %v", list.Jobs, err)
	}
	waitSysupdateJobTerminal(t, m.jobs, list.Jobs[0].ID)
	m.releaseTick(ctx)
	calls = f.CallsMatching("systemd-run")
	if len(calls) != 2 || !strings.Contains(strings.Join(calls[1].Args, " "), "--kind install") {
		t.Fatalf("auto-updates on did not start install in window: %+v", calls)
	}
}

func TestDownloadPinnedVersionWhenNewerReleaseAppears(t *testing.T) {
	root := imageHost(t, "0.7.12")
	useCore(t, "0.7.18")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.7.12")
	rel.add(t, key, "0.7.19", "0.7.19")

	f := cmdrunnertest.NewFake()
	f.On("systemctl", "is-active", deployUnit).Reply("inactive\n")
	f.On("systemd-run").Reply("")
	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	m := &Module{dir: stateDir, image: true, r: f, now: time.Now}
	m.useJobs(newQueue(t))
	ctx := context.Background()

	// Operator checks and sees 0.7.19.
	if c := m.CheckRelease(ctx); c.Latest != "0.7.19" {
		t.Fatalf("initial check = %+v", c)
	}

	// Before the operator clicks "Update to v0.7.19", 0.7.20 is published as /latest.
	rel.add(t, key, "0.7.20", "0.7.20")

	// API request pins version 0.7.19 and passes --version 0.7.19 to core-deploy.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/system-updates/image/download", strings.NewReader(`{"version":"0.7.19"}`))
	req.Header.Set("Content-Type", "application/json")
	newSysupdatesAPI(m).ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /system-updates/image/download = %d: %s", rec.Code, rec.Body.String())
	}
	var started CoreDeploy
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatalf("unmarshal deploy: %v", err)
	}
	if started.Version != "0.7.19" {
		t.Fatalf("started deploy version = %q, want 0.7.19", started.Version)
	}
	calls := f.CallsMatching("systemd-run")
	if len(calls) != 1 || !strings.Contains(strings.Join(calls[0].Args, " "), "--version 0.7.19") {
		t.Fatalf("systemd-run args = %+v, want --version 0.7.19", calls)
	}

	// Executing the pinned download stages 0.7.19, never 0.7.20.
	x := downloadRun(t)
	x.o.Version = "0.7.19"
	if res, why := x.download(ctx); res != DeployHealthy {
		t.Fatalf("pinned download: %s: %s", res, why)
	}
	if x.d.Version != "0.7.19" {
		t.Fatalf("deploy version = %q, want 0.7.19", x.d.Version)
	}
	want := []string{
		"core/homelab-core_0.7.19.raw",
		"homelab_0.7.19.efi",
		"homelab_0.7.19.root-verity.2c7357ed-ebd2-46d9-aec1-23d437ec2bf5.raw",
		"homelab_0.7.19.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw",
	}
	if got := staged(t); !slices.Equal(got, want) {
		t.Fatalf("staged = %v, want %v", got, want)
	}
	if rel.fetched("0.7.20/SHA256SUMS") || rel.fetched("0.7.20/core/homelab-core_0.7.20.raw") {
		t.Fatalf("pinned download fetched newer release 0.7.20: %v", rel.got)
	}

	// Invalid version is rejected with 400.
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodPost, "/system-updates/image/download", strings.NewReader(`{"version":"../bad"}`))
	badReq.Header.Set("Content-Type", "application/json")
	newSysupdatesAPI(m).ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid version status = %d, want 400", badRec.Code)
	}
}

func TestFailedCheckOfflinePreservesPriorRelease(t *testing.T) {
	root := imageHost(t, "0.7.12")
	useCore(t, "0.7.18")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.7.12")
	rel.add(t, key, "0.7.19", "0.7.19")

	stateDir := filepath.Join(root, "state")
	_ = os.MkdirAll(stateDir, 0o755)
	m := &Module{dir: stateDir, image: true, now: time.Now}

	// Succeed once so a previous check exists.
	if c := m.CheckRelease(context.Background()); c.Latest != "0.7.19" || c.Error != "" {
		t.Fatalf("initial check = %+v", c)
	}

	// Go offline.
	t.Setenv(releaseURLEnv, "http://127.0.0.1:1")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/system-updates/image/check", nil)
	newSysupdatesAPI(m).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("offline check status = %d: %s", rec.Code, rec.Body.String())
	}
	var st ImageStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if st.Release.Error == "" || st.Release.CheckedAt == nil {
		t.Fatalf("expected offline check error and timestamp, got %+v", st.Release)
	}
	if st.Release.Latest != "0.7.19" || st.Release.Image != "0.7.19" {
		t.Fatalf("offline check cleared prior release: %+v", st.Release)
	}
	if len(staged(t)) != 0 {
		t.Fatalf("offline check staged files: %v", staged(t))
	}
}

func TestPinnedDownloadFailureStagesNothing(t *testing.T) {
	imageHost(t, "0.7.12")
	useCore(t, "0.7.18")
	key := testKey(t)
	rel := newTestRelease(t, key, "0.7.12")
	rel.add(t, key, "0.7.19", "0.7.19")
	// Remove the core file so the download fails with 404 after signature verification.
	rel.mu.Lock()
	delete(rel.files, "0.7.19/core/homelab-core_0.7.19.raw")
	rel.mu.Unlock()

	x := downloadRun(t)
	x.o.Version = "0.7.19"
	res, why := x.download(context.Background())
	if res != DeployFailed || why != "Release 0.7.19 was not found on the release server." {
		t.Fatalf("download = %s (%q), want failed 404 plain message", res, why)
	}
	if strings.Contains(why, "127.0.0.1") || strings.Contains(why, "http://") {
		t.Fatalf("failure reason leaked URL/IP: %q", why)
	}
	if !strings.Contains(x.d.Log, "404 Not Found") {
		t.Fatalf("raw 404 error missing from log: %q", x.d.Log)
	}
	if x.d.Version != "0.7.19" {
		t.Fatalf("version = %q, want 0.7.19", x.d.Version)
	}
	// Only the resumable .download temp file may exist; nothing is staged in the update dirs.
	for _, f := range staged(t) {
		if !strings.HasPrefix(f, ".download/") {
			t.Fatalf("failed download staged file %q", f)
		}
	}
	m := &Module{image: true, now: time.Now}
	if st, err := m.ImageStatus(context.Background()); err != nil || len(st.Available) != 0 || len(st.Core.Available) != 0 {
		t.Fatalf("failed download exposed staged updates: avail=%v core=%v err=%v", st.Available, st.Core.Available, err)
	}
}

// writePartialAndReset sends a partial HTTP response (200 or 206) for data
// starting at offset, writes chunkLen bytes, then resets the TCP connection so
// the client sees a dropped connection mid-file (connection reset or unexpected EOF).
func writePartialAndReset(w http.ResponseWriter, r *http.Request, data []byte, chunkLen int) {
	offset := 0
	if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
		startStr, _, _ := strings.Cut(strings.TrimPrefix(rng, "bytes="), "-")
		if n, err := strconv.Atoi(startStr); err == nil && n >= 0 && n <= len(data) {
			offset = n
		}
	}
	remaining := data[offset:]
	if chunkLen > len(remaining) {
		chunkLen = len(remaining)
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijacker", http.StatusInternalServerError)
		return
	}
	conn, bw, err := hj.Hijack()
	if err != nil {
		return
	}
	if offset > 0 {
		fmt.Fprintf(bw, "HTTP/1.1 206 Partial Content\r\nContent-Length: %d\r\nContent-Range: bytes %d-%d/%d\r\n\r\n",
			len(remaining), offset, len(data)-1, len(data))
	} else {
		fmt.Fprintf(bw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", len(data))
	}
	_, _ = bw.Write(remaining[:chunkLen])
	_ = bw.Flush()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
}

func TestDownloadRetriesDroppedConnectionMidFile(t *testing.T) {
	imageHost(t, "0.7.20")
	useCore(t, "0.7.20")
	key := testKey(t)

	coreData := bytes.Repeat([]byte("core-payload-0.7.21-"), 4096)
	rootData := bytes.Repeat([]byte("root-payload-0.7.21-"), 4096)
	efiData := []byte("uki 0.7.21")
	verityData := []byte("verity 0.7.21")

	files := map[string][]byte{
		"core/homelab-core_0.7.21.raw": coreData,
		"homelab_0.7.21.efi":           efiData,
		"homelab_0.7.21.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw":        rootData,
		"homelab_0.7.21.root-verity.2c7357ed-ebd2-46d9-aec1-23d437ec2bf5.raw": verityData,
		"image": []byte("0.7.21\n"),
	}
	var sums strings.Builder
	served := map[string][]byte{"latest": []byte("0.7.21\n")}
	for name, b := range files {
		served["0.7.21/"+name] = b
		h := sha256.Sum256(b)
		sums.WriteString(hex.EncodeToString(h[:]) + "  " + name + "\n")
	}
	var sig bytes.Buffer
	if err := openpgp.DetachSign(&sig, key, strings.NewReader(sums.String()), nil); err != nil {
		t.Fatal(err)
	}
	served["0.7.21/SHA256SUMS"] = []byte(sums.String())
	served["0.7.21/SHA256SUMS.gpg"] = sig.Bytes()

	var mu sync.Mutex
	attempts := map[string]int{}
	ranges := map[string][]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		data, ok := served[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		attempts[name]++
		n := attempts[name]
		ranges[name] = append(ranges[name], r.Header.Get("Range"))
		mu.Unlock()

		// Drop the Live Extension file mid-body on attempts 1 and 2, then succeed on attempt 3.
		if name == "0.7.21/core/homelab-core_0.7.21.raw" && n <= 2 {
			writePartialAndReset(w, r, data, 16384)
			return
		}
		// Drop the OS Image root file mid-body on attempt 1, then succeed on attempt 2.
		if name == "0.7.21/homelab_0.7.21.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw" && n == 1 {
			writePartialAndReset(w, r, data, 20000)
			return
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	t.Setenv(releaseURLEnv, srv.URL)

	x := downloadRun(t)
	res, why := x.download(context.Background())
	if res != DeployHealthy || why != "" {
		t.Fatalf("download = %s (%q), want healthy\nlog:\n%s", res, why, x.d.Log)
	}

	mu.Lock()
	coreAttempts := attempts["0.7.21/core/homelab-core_0.7.21.raw"]
	coreRanges := slices.Clone(ranges["0.7.21/core/homelab-core_0.7.21.raw"])
	rootAttempts := attempts["0.7.21/homelab_0.7.21.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw"]
	rootRanges := slices.Clone(ranges["0.7.21/homelab_0.7.21.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw"])
	mu.Unlock()

	if coreAttempts != 3 {
		t.Fatalf("core attempts = %d, want 3 (ranges=%v)", coreAttempts, coreRanges)
	}
	if len(coreRanges) != 3 || coreRanges[0] != "" || coreRanges[1] != "bytes=16384-" || coreRanges[2] != "bytes=32768-" {
		t.Fatalf("core ranges = %v, want ['', 'bytes=16384-', 'bytes=32768-']", coreRanges)
	}
	if rootAttempts != 2 {
		t.Fatalf("root attempts = %d, want 2 (ranges=%v)", rootAttempts, rootRanges)
	}
	if len(rootRanges) != 2 || rootRanges[0] != "" || rootRanges[1] != "bytes=20000-" {
		t.Fatalf("root ranges = %v, want ['', 'bytes=20000-']", rootRanges)
	}

	gotCore, err := os.ReadFile(filepath.Join(imageUpdates, "core", "homelab-core_0.7.21.raw"))
	if err != nil || !bytes.Equal(gotCore, coreData) {
		t.Fatalf("staged core mismatch: err=%v len=%d", err, len(gotCore))
	}
	gotRoot, err := os.ReadFile(filepath.Join(imageUpdates, "homelab_0.7.21.root.4f68bce3-e8cd-4db1-96e7-fbcaf984b709.raw"))
	if err != nil || !bytes.Equal(gotRoot, rootData) {
		t.Fatalf("staged root mismatch: err=%v len=%d", err, len(gotRoot))
	}
	if !strings.Contains(x.d.Log, "attempt 1/4 failed") || !strings.Contains(x.d.Log, "retrying in") {
		t.Fatalf("retry details missing from log:\n%s", x.d.Log)
	}
}

func TestDownloadRetriesExhaustedPlainMessage(t *testing.T) {
	cases := []struct {
		name      string
		fail      func(w http.ResponseWriter, r *http.Request, data []byte)
		logExpect string
	}{
		{
			name: "dropped connection",
			fail: func(w http.ResponseWriter, r *http.Request, data []byte) {
				writePartialAndReset(w, r, data, 4096)
			},
			logExpect: "download failed after 4 attempt(s):",
		},
		{
			name: "http 503",
			fail: func(w http.ResponseWriter, _ *http.Request, _ []byte) {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			},
			logExpect: "503 Service Unavailable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			imageHost(t, "0.7.20")
			useCore(t, "0.7.20")
			key := testKey(t)

			coreData := bytes.Repeat([]byte("core-0.7.21-"), 4096)
			h := sha256.Sum256(coreData)
			imgSum := sha256.Sum256([]byte("0.7.20\n"))
			sums := hex.EncodeToString(h[:]) + "  core/homelab-core_0.7.21.raw\n" +
				hex.EncodeToString(imgSum[:]) + "  image\n"
			var sig bytes.Buffer
			if err := openpgp.DetachSign(&sig, key, strings.NewReader(sums), nil); err != nil {
				t.Fatal(err)
			}
			served := map[string][]byte{
				"latest":                              []byte("0.7.21\n"),
				"0.7.21/SHA256SUMS":                   []byte(sums),
				"0.7.21/SHA256SUMS.gpg":               sig.Bytes(),
				"0.7.21/image":                        []byte("0.7.20\n"),
				"0.7.21/core/homelab-core_0.7.21.raw": coreData,
			}

			var coreHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				name := strings.TrimPrefix(r.URL.Path, "/")
				data, ok := served[name]
				if !ok {
					http.NotFound(w, r)
					return
				}
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.WriteHeader(http.StatusOK)
					return
				}
				if name == "0.7.21/core/homelab-core_0.7.21.raw" {
					coreHits.Add(1)
					tc.fail(w, r, data)
					return
				}
				_, _ = w.Write(data)
			}))
			defer srv.Close()
			t.Setenv(releaseURLEnv, srv.URL)

			x := downloadRun(t)
			res, why := x.download(context.Background())
			if res != DeployFailed {
				t.Fatalf("download = %s (%q), want failed", res, why)
			}
			if got := coreHits.Load(); got != 4 {
				t.Fatalf("attempts = %d, want 4", got)
			}
			want := "Could not download release 0.7.21 after 4 attempts. Retry continues where it stopped."
			if why != want {
				t.Fatalf("reason = %q, want %q", why, want)
			}
			for _, bad := range []string{"127.0.0.1", "::1", "read tcp", "connection reset", "EOF", "http://", "503"} {
				if strings.Contains(why, bad) {
					t.Fatalf("reason leaked technical detail %q: %q", bad, why)
				}
			}
			if !strings.Contains(x.d.Log, tc.logExpect) {
				t.Fatalf("raw error %q missing from log:\n%s", tc.logExpect, x.d.Log)
			}
		})
	}
}

func TestDownloadNonRetryableErrorsFailImmediately(t *testing.T) {
	t.Run("404 not found", func(t *testing.T) {
		imageHost(t, "0.7.20")
		useCore(t, "0.7.20")
		key := testKey(t)
		rel := newTestRelease(t, key, "0.7.20")
		rel.add(t, key, "0.7.21", "0.7.20")
		rel.mu.Lock()
		delete(rel.files, "0.7.21/core/homelab-core_0.7.21.raw")
		rel.mu.Unlock()

		x := downloadRun(t)
		res, why := x.download(context.Background())
		if res != DeployFailed || why != "Release 0.7.21 was not found on the release server." {
			t.Fatalf("download = %s (%q)", res, why)
		}
		rel.mu.Lock()
		hits := 0
		for _, g := range rel.got {
			if g == "0.7.21/core/homelab-core_0.7.21.raw" {
				hits++
			}
		}
		rel.mu.Unlock()
		// 1 HEAD from roomFor + 1 GET from fetchFile (no retries).
		if hits != 2 {
			t.Fatalf("404 file hits = %d, want 2 (1 HEAD + 1 GET, no retries)", hits)
		}
	})

	t.Run("checksum mismatch", func(t *testing.T) {
		imageHost(t, "0.7.20")
		useCore(t, "0.7.20")
		key := testKey(t)
		rel := newTestRelease(t, key, "0.7.20")
		rel.add(t, key, "0.7.21", "0.7.20")
		rel.mu.Lock()
		rel.files["0.7.21/core/homelab-core_0.7.21.raw"] = []byte("corrupt")
		rel.mu.Unlock()

		x := downloadRun(t)
		res, why := x.download(context.Background())
		if res != DeployFailed || !strings.Contains(why, "does not match its sum") {
			t.Fatalf("download = %s (%q)", res, why)
		}
		rel.mu.Lock()
		hits := 0
		for _, g := range rel.got {
			if g == "0.7.21/core/homelab-core_0.7.21.raw" {
				hits++
			}
		}
		rel.mu.Unlock()
		if hits != 2 {
			t.Fatalf("checksum mismatch file hits = %d, want 2 (1 HEAD + 1 GET, no retries)", hits)
		}
	})

	t.Run("bad signature", func(t *testing.T) {
		imageHost(t, "0.7.20")
		useCore(t, "0.7.20")
		testKey(t)
		other, _ := openpgp.NewEntity("other", "", "other@example.com", nil)
		rel := newTestRelease(t, other, "0.7.21")

		x := downloadRun(t)
		res, why := x.download(context.Background())
		if res != DeployFailed || why != "SHA256SUMS of 0.7.21 is not signed by the release key." {
			t.Fatalf("download = %s (%q)", res, why)
		}
		rel.mu.Lock()
		hits := 0
		for _, g := range rel.got {
			if g == "0.7.21/SHA256SUMS" {
				hits++
			}
		}
		rel.mu.Unlock()
		if hits != 1 {
			t.Fatalf("bad signature SHA256SUMS hits = %d, want 1 (no retries)", hits)
		}
	})

	t.Run("disk full", func(t *testing.T) {
		ctx := context.Background()
		err := &os.PathError{Op: "write", Path: "/var/lib/homelab/updates/.download/0.7.21/core.raw", Err: syscall.ENOSPC}
		if isTransientDownloadError(ctx, err) {
			t.Fatal("ENOSPC should not be retryable")
		}
		got := downloadFailureReason("0.7.21", 1, err, true)
		want := "Not enough disk space to download release 0.7.21. Free space and retry."
		if got != want {
			t.Fatalf("reason = %q, want %q", got, want)
		}
	})
}

func TestDownloadCancelDuringBackoff(t *testing.T) {
	imageHost(t, "0.7.20")
	useCore(t, "0.7.20")
	key := testKey(t)

	coreData := bytes.Repeat([]byte("core-cancel-"), 4096)
	h := sha256.Sum256(coreData)
	imgSum := sha256.Sum256([]byte("0.7.20\n"))
	sums := hex.EncodeToString(h[:]) + "  core/homelab-core_0.7.21.raw\n" +
		hex.EncodeToString(imgSum[:]) + "  image\n"
	var sig bytes.Buffer
	if err := openpgp.DetachSign(&sig, key, strings.NewReader(sums), nil); err != nil {
		t.Fatal(err)
	}
	served := map[string][]byte{
		"latest":                              []byte("0.7.21\n"),
		"0.7.21/SHA256SUMS":                   []byte(sums),
		"0.7.21/SHA256SUMS.gpg":               sig.Bytes(),
		"0.7.21/image":                        []byte("0.7.20\n"),
		"0.7.21/core/homelab-core_0.7.21.raw": coreData,
	}

	var coreHits atomic.Int32
	firstDropped := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		data, ok := served[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			return
		}
		if name == "0.7.21/core/homelab-core_0.7.21.raw" {
			n := coreHits.Add(1)
			writePartialAndReset(w, r, data, 4096)
			if n == 1 {
				close(firstDropped)
			}
			return
		}
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	t.Setenv(releaseURLEnv, srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	x := downloadRun(t)
	x.retryDelays = []time.Duration{10 * time.Second, 10 * time.Second, 10 * time.Second}

	done := make(chan struct{})
	var res, why string
	start := time.Now()
	go func() {
		defer close(done)
		res, why = x.download(ctx)
	}()

	<-firstDropped
	// Wait briefly so fetchFileWithRetry enters the 10s backoff sleep, then cancel.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("download did not stop promptly when canceled during backoff")
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancel took %s, expected prompt exit during backoff", elapsed)
	}
	if res != DeployInterrupted {
		t.Fatalf("download = %s (%q), want interrupted", res, why)
	}
	if got := coreHits.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1 (should not retry after cancel)", got)
	}
	partialPath := filepath.Join(imageUpdates, ".download", "0.7.21", "core", "homelab-core_0.7.21.raw")
	if fi, err := os.Stat(partialPath); err != nil || fi.Size() == 0 {
		t.Fatalf("partial file should remain for future resume: err=%v", err)
	}
}
