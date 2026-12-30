package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/notifications/notifytest"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
	"homelab-ngx.com/core/internal/systemd"
)

// The tests' folders live under the test TMPDIR, which is under /tmp; the
// rule that keeps /tmp out of a backup is tested on its own
// (TestPathSourceRules).
func init() { pathDenied = []string{"/proc", "/sys", "/dev", "/run", "/nix"} }

type fakePinger struct {
	mu    sync.Mutex
	pings []string
}

func (f *fakePinger) Ping(_ context.Context, url string) {
	f.mu.Lock()
	f.pings = append(f.pings, url)
	f.mu.Unlock()
}

func (f *fakePinger) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.pings...)
}

// fakeStacks is the stacks as backups sees them.
type fakeStacks struct {
	mu              sync.Mutex
	folders         []StackFolders
	hooks           map[string]stackbackup.Hooks
	snapData        map[string]stackbackup.SnapshotData
	snapErr         map[string]error
	sshKeys         stackbackup.SSHKeys
	sshErr          error
	err             error
	prepErr         map[string]error // by stack
	afterErr        map[string]error // by stack
	restoredErr     map[string]error // by stack
	prepared        []string         // "stack/unit"
	after           []string         // "stack/unit"
	restored        []string         // "stack/unit"
	reads           int
	installed       map[string]bool
	stateRoot       string
	stateMissingArr string
	checkManifest   func(raw json.RawMessage, minVersion, coreVersion string) error
	installedSnaps  []stackbackup.RestoreInput
	installErr      map[string]error
	startedStacks   []string
	startErr        map[string]error
	startBlock      map[string]chan struct{}
	restoredLinks   []stackbackup.Link

	installedInfo   map[string]stackbackup.InstalledRestoreInfo
	instPrepErr     error
	instCommitErr   error
	instStagingDir  string
	instPrepSpecs   []stackbackup.InstalledRestoreSpec
	instCommitted   []string
	instAborted     []string
	instCommitBlock chan struct{}
}

func (f *fakeStacks) BackupFolders(context.Context) ([]StackFolders, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.folders, f.err
}

func (f *fakeStacks) BackupHooks(_ context.Context, stack string) (stackbackup.Hooks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return stackbackup.Hooks{}, f.err
	}
	if h, ok := f.hooks[stack]; ok {
		return h, nil
	}
	for _, sf := range f.folders {
		if sf.Stack == stack {
			return stackbackup.Hooks{Prepare: sf.Prepare, After: sf.After, Restored: sf.Restored}, nil
		}
	}
	return stackbackup.Hooks{}, nil
}

func (f *fakeStacks) BackupSnapshotData(_ context.Context, stack string) (stackbackup.SnapshotData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return stackbackup.SnapshotData{}, f.err
	}
	if err, ok := f.snapErr[stack]; ok && err != nil {
		return stackbackup.SnapshotData{}, err
	}
	if d, ok := f.snapData[stack]; ok {
		return d, nil
	}
	return stackbackup.SnapshotData{
		Name:     stack,
		Source:   "github:example/" + stack,
		URL:      "https://github.com/example/" + stack,
		Commit:   "0123456789abcdef0123456789abcdef01234567",
		Manifest: json.RawMessage(`{"version":"1.1","name":"` + stack + `"}`),
	}, nil
}

func (f *fakeStacks) ExportSSHKeys(context.Context) (stackbackup.SSHKeys, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return stackbackup.SSHKeys{}, f.err
	}
	if f.sshErr != nil {
		return stackbackup.SSHKeys{}, f.sshErr
	}
	return f.sshKeys, nil
}

func (f *fakeStacks) RunPrepare(_ context.Context, stack, unit string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepared = append(f.prepared, stack+"/"+unit)
	return f.prepErr[stack]
}

func (f *fakeStacks) RunAfter(_ context.Context, stack, unit string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.after = append(f.after, stack+"/"+unit)
	return f.afterErr[stack]
}

func (f *fakeStacks) RunRestored(_ context.Context, stack, unit string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored = append(f.restored, stack+"/"+unit)
	return f.restoredErr[stack]
}

func (f *fakeStacks) IsInstalled(_ context.Context, stack string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.installedInfo[stack]; ok {
		return info.Installed, nil
	}
	return f.installed[stack], nil
}

type fakeRestoreSession struct {
	f           *fakeStacks
	name        string
	stagingDir  string
	previousDir string
	autostart   bool
}

func (s *fakeRestoreSession) StagingDir() string  { return s.stagingDir }
func (s *fakeRestoreSession) PreviousDir() string { return s.previousDir }
func (s *fakeRestoreSession) Autostart() bool     { return s.autostart }

func (s *fakeRestoreSession) Commit(ctx context.Context) error {
	s.f.mu.Lock()
	ch := s.f.instCommitBlock
	err := s.f.instCommitErr
	s.f.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil {
		return err
	}
	s.f.mu.Lock()
	s.f.instCommitted = append(s.f.instCommitted, s.name)
	s.f.mu.Unlock()
	return nil
}

func (s *fakeRestoreSession) Abort(_ context.Context) {
	s.f.mu.Lock()
	s.f.instAborted = append(s.f.instAborted, s.name)
	s.f.mu.Unlock()
}

func (f *fakeStacks) InstalledRestoreInfo(_ context.Context, name, _ string, _ time.Time) (stackbackup.InstalledRestoreInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.installedInfo[name]; ok {
		return info, nil
	}
	if f.installed[name] {
		return stackbackup.InstalledRestoreInfo{Installed: true}, nil
	}
	return stackbackup.InstalledRestoreInfo{}, nil
}

func (f *fakeStacks) PrepareInstalledRestore(_ context.Context, spec stackbackup.InstalledRestoreSpec) (stackbackup.RestoreSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instPrepSpecs = append(f.instPrepSpecs, spec)
	if f.instPrepErr != nil {
		return nil, f.instPrepErr
	}
	info := f.installedInfo[spec.Name]
	staging := f.instStagingDir
	if staging == "" {
		staging = filepath.Join(filepath.Dir(info.StateDir), spec.Name+".restore")
	}
	return &fakeRestoreSession{
		f:           f,
		name:        spec.Name,
		stagingDir:  staging,
		previousDir: filepath.Join(filepath.Dir(info.StateDir), spec.Name+".old"),
		autostart:   info.Autostart,
	}, nil
}

func (f *fakeStacks) DefaultRestoreStateDir(_ context.Context, stack string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stateMissingArr != "" {
		return "", f.stateMissingArr, nil
	}
	root := f.stateRoot
	if root == "" {
		root = "/var/lib/homelab/appdata/stacks"
	}
	return filepath.Join(root, stack), "", nil
}

func (f *fakeStacks) CheckRestoreManifest(raw json.RawMessage, minVersion, coreVersion string) error {
	f.mu.Lock()
	fn := f.checkManifest
	f.mu.Unlock()
	if fn != nil {
		return fn(raw, minVersion, coreVersion)
	}
	var head struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &head) == nil && strings.HasPrefix(head.Version, "2.") {
		return fmt.Errorf("Update this server to Live Extension %s or later first", coreVersion)
	}
	return nil
}

func (f *fakeStacks) PrepareRestoreStateDir(_ context.Context, stack string) (string, bool, error) {
	dir, miss, err := f.DefaultRestoreStateDir(context.Background(), stack)
	if err != nil {
		return "", false, err
	}
	if miss != "" {
		return "", false, fmt.Errorf("array %s is not mounted", miss)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false, err
	}
	return dir, true, nil
}

func (f *fakeStacks) InstallFromBackup(_ context.Context, in stackbackup.RestoreInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.installErr[in.Name]; err != nil {
		return err
	}
	if f.installed == nil {
		f.installed = map[string]bool{}
	}
	f.installed[in.Name] = true
	f.installedSnaps = append(f.installedSnaps, in)
	return nil
}

func (f *fakeStacks) StartAndWait(ctx context.Context, stack string) error {
	f.mu.Lock()
	ch := f.startBlock[stack]
	err := f.startErr[stack]
	f.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	f.startedStacks = append(f.startedStacks, stack)
	f.mu.Unlock()
	return err
}

func (f *fakeStacks) RestoreLinks(_ context.Context, links []stackbackup.Link) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restoredLinks = append(f.restoredLinks, links...)
	return nil
}

type harness struct {
	t      *testing.T
	svc    *Service
	fake   *cmdrunnertest.Fake
	st     *store.Store
	q      *store.Queries
	hc     *fakePinger
	stacks *fakeStacks
	notify *notifications.Notifier
	dir    string // holds every directory of the service
	data   string // a folder to back up

	mu            sync.Mutex
	now           time.Time
	specs         []*runfile.Spec                    // every non-probe spec a launch carried
	launches      []cmdrunner.Cmd                    // every non-probe systemd-run call
	probeSpecs    []*runfile.Spec                    // every probe spec a launch carried
	probeLaunches []cmdrunner.Cmd                    // every probe systemd-run call
	state         func(*runfile.Spec) *runfile.State // what the "runner" leaves; nil leaves nothing
	probeState    func(*runfile.Spec) *runfile.State // overrides default probe result when non-nil
	active        bool                               // what systemctl show says about the unit
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func newKeyFile(t *testing.T) string {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "keys.txt")
	if err := os.WriteFile(p, []byte("# public key: "+id.Recipient().String()+"\n"+id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, _ := storetest.Open(t)
	dir := t.TempDir()
	h := &harness{
		t: t, fake: cmdrunnertest.NewFake(), st: st, q: st.Queries(), hc: &fakePinger{}, stacks: &fakeStacks{},
		dir: dir, data: filepath.Join(dir, "data"), now: time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC),
	}
	for _, d := range []string{h.data, filepath.Join(dir, "stacks")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		Runner: "/nix/store/x-runner/bin/homelab-backup-runner", KeyFile: newKeyFile(t),
		StateDir: filepath.Join(dir, "state"), RunDir: filepath.Join(dir, "run"), CacheDir: filepath.Join(dir, "cache"),
		ServerID:   "11111111-2222-4333-8444-555555555555",
		ServerName: func(context.Context) string { return "testbox" },
		PoolMounts: func() []string { return []string{"/pool"} },
	}
	h.svc = New(cfg, systemd.New(h.fake, systemd.WithPollInterval(time.Millisecond)), h.fake, st, jobstest.Start(t, st), h.stacks, nil, h.hc,
		slog.New(slog.NewTextHandler(testWriter{t}, nil)))
	h.svc.pollEvery, h.svc.retryEvery = time.Millisecond, time.Millisecond
	h.svc.now = h.clock
	h.svc.started = h.clock()

	// The runner: record the spec, delete it as the real one does, and leave
	// the state the test asked for.
	h.fake.On("systemd-run").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		specPath, statePath := argAfter(c.Args, "--spec"), argAfter(c.Args, "--state")
		spec, err := runfile.ReadSpec(specPath)
		if err != nil {
			return cmdrunner.Result{}, err
		}
		_ = os.Remove(specPath)
		if spec.Probe != nil {
			h.mu.Lock()
			h.probeSpecs = append(h.probeSpecs, spec)
			h.probeLaunches = append(h.probeLaunches, c)
			mk := h.probeState
			now := h.now
			h.mu.Unlock()
			var st *runfile.State
			if mk != nil {
				st = mk(spec)
			} else {
				res := &runfile.ProbeResult{
					Status:      runfile.StatusOK,
					RepoVersion: 2,
					Initialized: spec.Probe.Init,
				}
				if spec.Probe.Mode == runfile.ProbeExisting {
					res.Servers = []runfile.ServerSummary{{
						ServerID:    "srv-1",
						ServerName:  "homelab",
						Stacks:      2,
						LastBackup:  now.Add(-time.Hour),
						CoreVersion: "0.7.10",
					}}
				}
				st = &runfile.State{
					Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
					Result: runfile.ResultSuccess, Probe: res,
				}
			}
			if st != nil {
				if err := runfile.WriteState(statePath, st); err != nil {
					return cmdrunner.Result{}, err
				}
			}
			return cmdrunner.Result{}, nil
		}
		h.mu.Lock()
		h.specs = append(h.specs, spec)
		h.launches = append(h.launches, c)
		mk := h.state
		h.mu.Unlock()
		if mk != nil {
			if st := mk(spec); st != nil {
				if err := runfile.WriteState(statePath, st); err != nil {
					return cmdrunner.Result{}, err
				}
			}
		}
		return cmdrunner.Result{}, nil
	})
	h.fake.On("systemctl", "set-property").Reply("")
	h.fake.On("systemctl", "show").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		unit := ""
		for _, a := range c.Args {
			if strings.HasSuffix(a, ".service") {
				unit = a
			}
		}
		h.mu.Lock()
		state := "inactive"
		if h.active {
			state = "active"
		}
		h.mu.Unlock()
		return cmdrunner.Result{Stdout: "Id=" + unit + "\nActiveState=" + state + "\n"}, nil
	})
	t.Cleanup(h.svc.Wait)
	return h
}

func (h *harness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

func (h *harness) setState(fn func(*runfile.Spec) *runfile.State) {
	h.mu.Lock()
	h.state = fn
	h.mu.Unlock()
}

func (h *harness) setProbeState(fn func(*runfile.Spec) *runfile.State) {
	h.mu.Lock()
	h.probeState = fn
	h.mu.Unlock()
}

func (h *harness) probeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.probeSpecs)
}

func (h *harness) lastProbeSpec() *runfile.Spec {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.probeSpecs) == 0 {
		h.t.Fatal("no probe was launched")
	}
	return h.probeSpecs[len(h.probeSpecs)-1]
}

func (h *harness) setActive(v bool) {
	h.mu.Lock()
	h.active = v
	h.mu.Unlock()
}

func (h *harness) lastSpec() *runfile.Spec {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.specs) == 0 {
		h.t.Fatal("no run was launched")
	}
	return h.specs[len(h.specs)-1]
}

func (h *harness) lastLaunch() cmdrunner.Cmd {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.launches) == 0 {
		h.t.Fatal("no run was launched")
	}
	return h.launches[len(h.launches)-1]
}

func (h *harness) launchCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.launches)
}

// withNotifier gives the service a notifier that posts to a fake webhook
// and returns a reader of the titles it pushed.
func (h *harness) withNotifier() func() []string {
	h.t.Helper()
	var mu sync.Mutex
	var titles []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		titles = append(titles, notifytest.Title(r))
		mu.Unlock()
	}))
	h.t.Cleanup(srv.Close)
	h.notify = notifications.New(notifytest.Config(h.t, srv.URL), nil, nil)
	h.svc.notify = h.notify
	h.svc.jobs.UseNotifier(h.notify)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), titles...)
	}
}

// open reports whether the problem key is open.
func (h *harness) open(key string) bool {
	h.t.Helper()
	ps, err := h.notify.OpenProblems(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	for _, p := range ps {
		if p.Key == key {
			return true
		}
	}
	return false
}

const (
	s3Secret   = "s3-SECRET-key-value"
	resticPass = "restic-SECRET-password"
	resticEnv  = "restic-SECRET-env-value"
)

func s3Input(name string) DestinationInput {
	return DestinationInput{Name: name, Kind: KindS3, DeleteRemoved: true, S3: &S3Input{
		Endpoint: "https://s3.example.com", Region: "eu", Bucket: "bucket", Prefix: "/host/", AccessKeyId: "AKID",
		SecretAccessKey: s3Secret,
	}}
}

func resticInput(name, repo, password string) DestinationInput {
	env := map[string]string{"AWS_SECRET_ACCESS_KEY": resticEnv}
	intent := IntentNew
	if password != "" {
		intent = IntentExisting
	}
	return DestinationInput{Name: name, Kind: KindRestic, Keep: Keep{Daily: 7, Weekly: 4},
		Restic: &ResticInput{Intent: intent, Repository: repo, Password: password, Env: &env}}
}

func (h *harness) dest(in DestinationInput) Destination {
	h.t.Helper()
	c, err := h.svc.CreateDestination(context.Background(), in)
	if err != nil {
		h.t.Fatalf("create destination %s: %v", in.Name, err)
	}
	return c.Destination
}

// backup creates a backup of the harness's data folder to one new S3
// destination, scheduled nightly.
func (h *harness) backup(name string) Backup {
	h.t.Helper()
	d := h.dest(s3Input(name + " bucket"))
	b, err := h.svc.Create(context.Background(), BackupInput{
		Name: name, Schedule: "0 4 * * *", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: h.data}},
	})
	if err != nil {
		h.t.Fatalf("create backup %s: %v", name, err)
	}
	return b
}

// finalState is a runner's last word: every item of the spec on every
// destination with result, plus the destination items.
func finalState(spec *runfile.Spec, result, folderResult string) *runfile.State {
	now := time.Date(2026, 11, 16, 12, 0, 5, 0, time.UTC)
	st := &runfile.State{Version: runfile.Version, RunID: spec.RunID, StartedAt: now, UpdatedAt: now, FinishedAt: &now, Result: result}
	for _, d := range spec.Destinations {
		st.Items = append(st.Items, runfile.Item{
			Kind: runfile.ItemDestination, DestinationID: d.ID, Destination: d.Name, Result: runfile.ResultSuccess,
			StartedAt: &now, FinishedAt: &now,
		})
		addItem := func(label, path, fail, note string) {
			it := runfile.Item{
				Kind: runfile.ItemFolder, DestinationID: d.ID, Destination: d.Name, Label: label, Path: path,
				Result: folderResult, Files: 3, Bytes: 1000, StartedAt: &now, FinishedAt: &now, Note: note,
			}
			if fail != "" {
				it.Result, it.Error, it.Files, it.Bytes = runfile.ResultFailure, fail, 0, 0
			} else if folderResult != runfile.ResultSuccess {
				it.Error = "copy failed"
			}
			st.Items = append(st.Items, it)
		}
		if d.Kind == runfile.KindRestic {
			for _, sk := range spec.Stacks {
				fail := sk.Fail
				if fail == "" {
					for _, sf := range sk.Folders {
						if sf.Fail != "" {
							fail = sf.Fail
							break
						}
					}
				}
				label := sk.Label
				if label == "" {
					label = sk.Name
				}
				addItem(label, "", fail, sk.Note)
			}
		} else {
			for _, sk := range spec.Stacks {
				if len(sk.Folders) == 0 {
					if sk.Fail != "" {
						addItem(sk.Label, "", sk.Fail, sk.Note)
					}
					continue
				}
				for _, sf := range sk.Folders {
					fail := sk.Fail
					if fail == "" {
						fail = sf.Fail
					}
					note := sf.Note
					if note == "" {
						note = sk.Note
					}
					addItem(sk.Name+": "+sf.Label, sf.Path, fail, note)
				}
			}
		}
		for _, f := range spec.Folders {
			addItem(f.Label, f.Path, f.Fail, f.Note)
		}
		if spec.Server != nil && d.Kind == runfile.KindRestic {
			addItem(spec.Server.Label, "", spec.Server.Fail, spec.Server.Note)
		}
	}
	return st
}

func succeed(spec *runfile.Spec) *runfile.State {
	return finalState(spec, runfile.ResultSuccess, runfile.ResultSuccess)
}

// wait waits until no job is left to run and the runs they watch are recorded.
func (h *harness) wait() {
	h.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		l, err := h.svc.jobs.List(context.Background(), jobs.ListOptions{Filter: jobs.FilterActive, Limit: 10})
		if err != nil {
			h.t.Fatal(err)
		}
		if len(l.Jobs) == 0 {
			break
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("jobs did not finish: %+v", l.Jobs)
		}
		time.Sleep(time.Millisecond)
	}
	h.svc.Wait()
}

// trigger starts the backup and returns the id of its run once it has one,
// however long the queue takes to get to it.
func (h *harness) trigger(id int64) int64 {
	h.t.Helper()
	runID, jobID, err := h.svc.TriggerWithJob(context.Background(), id, TriggerManual)
	if err != nil {
		h.t.Fatalf("trigger: %v", err)
	}
	if runID != 0 {
		return runID
	}
	waitFor(h.t, func() bool {
		j, err := h.svc.jobs.Get(context.Background(), *jobID)
		return err == nil && j.Links.FeatureRecordKind == "backup_run"
	})
	return h.runOfJob(*jobID)
}

// run triggers the backup and waits for the run to be recorded.
func (h *harness) run(id int64) store.BackupRun {
	h.t.Helper()
	runID := h.trigger(id)
	h.wait()
	return h.runRow(runID)
}

// runOfJob is the id of the run a backup job made.
func (h *harness) runOfJob(jobID int64) int64 {
	h.t.Helper()
	j, err := h.svc.jobs.Get(context.Background(), jobID)
	if err != nil {
		h.t.Fatal(err)
	}
	id, err := strconv.ParseInt(j.Links.FeatureRecordID, 10, 64)
	if err != nil || j.Links.FeatureRecordKind != "backup_run" {
		h.t.Fatalf("job %d has no run: %+v", jobID, j.Links)
	}
	return id
}

func (h *harness) runRow(id int64) store.BackupRun {
	h.t.Helper()
	r, err := h.q.GetBackupRun(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) items(runID int64) []store.BackupRunItem {
	h.t.Helper()
	it, err := h.q.ListBackupRunItems(context.Background(), runID)
	if err != nil {
		h.t.Fatal(err)
	}
	return it
}

func invalidCode(err error) string {
	var inv *InvalidError
	if errors.As(err, &inv) {
		return inv.Code
	}
	return ""
}

// call registers the backups operations on a real operator API and answers
// one request, decoding a 2xx body into out.
func call(t *testing.T, h *harness, method, path, body string, out any) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	NewHTTP(h.svc).Register(httpx.APIs{Operator: httpx.NewAPI(mux, "t", "1")})
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	if w.Code < 300 && out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
		}
	}
	return w.Code, m
}

type (
	cmdrunnerCmd    = cmdrunner.Cmd
	cmdrunnerResult = cmdrunner.Result
)
