package sysupdates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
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
	return &deployRun{o: RunOptions{ID: 1, Kind: KindDownload}, st: deployStore{path: filepath.Join(t.TempDir(), deployFile)}, now: time.Now}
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
