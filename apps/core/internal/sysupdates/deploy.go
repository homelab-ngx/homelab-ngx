package sysupdates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/notifications"
)

// An update (image.go, fetch.go) can restart the daemon, and a restart kills
// everything in the daemon's cgroup, so the work runs in a transient unit of
// its own (the daemon binary's `core-deploy` subcommand, see RunDeploy). That
// process owns the record and writes it to a file; the daemon starts it and
// reads the file.

const (
	deployUnit  = "homelab-core-deploy.service"
	deployFile  = "core-deploys.json"
	keepDeploys = 30
	// A record still "running" this long after its unit is gone was killed.
	deployStartGrace = 20 * time.Second
	// The memory a build's unit uses before the kernel reclaims its cache.
	buildMemoryHigh = "4G"
)

// CoreDeploy results.
const (
	DeployRunning     = "running"
	DeployHealthy     = "healthy"
	DeployRolledBack  = "rolled_back"
	DeployBuildFailed = "build_failed"
	DeployFailed      = "failed"
	DeployInterrupted = "interrupted"
)

// The steps of an update. The dashboard and the CLI word them; the record's
// phase carries the words below, for the log and the notifications.
const (
	StepFetch    = "fetch"
	StepBuild    = "build"
	StepPrepare  = "prepare"
	StepVerify   = "verify"
	StepDownload = "download"
	StepInstall  = "install"
	StepApply    = "apply"
	StepRestart  = "restart"
	StepHealth   = "health"
)

// deploySteps are the steps each kind of update goes through.
var deploySteps = map[string][]string{
	KindBuild:       {StepFetch, StepBuild, StepPrepare},
	KindDownload:    {StepVerify, StepDownload, StepPrepare},
	KindCoreUpdate:  {StepApply, StepRestart, StepHealth},
	KindImageUpdate: {StepInstall},
	KindInstall:     {StepInstall, StepApply, StepRestart, StepHealth},
}

var stepWords = map[string]string{
	StepFetch: "Fetch", StepBuild: "Build", StepPrepare: "Prepare", StepVerify: "Verify signature", StepDownload: "Download",
	StepInstall: "Install for next reboot", StepApply: "Apply Live Extension", StepRestart: "Restart", StepHealth: "Health check",
}

// withSteps gives a record its steps. One written before records carried
// them has its phase to go by: a step's words, or "Roll back", which
// follows a failed health check.
func withSteps(d CoreDeploy) CoreDeploy {
	if len(d.Steps) == 0 {
		d.Steps = slices.Clone(deploySteps[d.Kind])
	}
	if d.Steps == nil {
		d.Steps = []string{}
	}
	if d.Step == "" {
		for step, words := range stepWords {
			if d.Phase == words && slices.Contains(d.Steps, step) {
				d.Step = step
			}
		}
		if d.Step == "" && d.Phase == "Apply core" && slices.Contains(d.Steps, StepApply) {
			d.Step = StepApply
		}
		if d.Step == "" && (d.Phase == "Roll back" || d.Result == DeployRolledBack) && slices.Contains(d.Steps, StepHealth) {
			d.Step = StepHealth
		}
		if d.Result == DeployHealthy && (strings.HasPrefix(d.Phase, "Already") || strings.HasPrefix(d.Phase, "Up to date")) {
			d.Unchanged = true
		}
	}
	return d
}

// CoreDeploy is one update operation: a build, a download or an install.
type CoreDeploy struct {
	Id          int64      `json:"id" doc:"Start time in unix milliseconds."`
	JobId       *int64     `json:"job_id,omitempty" doc:"Durable job identifier when tracked in Jobs."`
	Kind        string     `json:"kind" enum:"build,download,core-update,image-update,install"`
	Rev         string     `json:"rev" doc:"The commit of main a build is of; empty until it is fetched, and for every other kind."`
	Version     string     `json:"version,omitempty" doc:"The OS Image or Live Extension version built, downloaded or installed."`
	Phase       string     `json:"phase" doc:"What it is doing now, or did last, in words. Read step for where it is."`
	Steps       []string   `json:"steps" enum:"fetch,build,prepare,verify,download,install,apply,restart,health" doc:"The steps this kind of operation goes through, in order."`
	Step        string     `json:"step,omitempty" enum:"fetch,build,prepare,verify,download,install,apply,restart,health" doc:"The step it is on, or stopped on. A healthy operation has done every step. Absent before the first."`
	Unchanged   bool       `json:"unchanged,omitempty" doc:"It found nothing newer and changed nothing."`
	RollingBack bool       `json:"rolling_back,omitempty" doc:"The health check failed and it is going back to the version before."`
	Result      string     `json:"result" enum:"running,healthy,rolled_back,build_failed,failed,interrupted"`
	Reason      string     `json:"reason" doc:"Why it failed or was rolled back."`
	FailedUnits []string   `json:"failed_units" doc:"Units that failed during the operation. They do not undo it."`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	Log         string     `json:"log" doc:"The end of the operation's output."`
}

// Errors the deploy operations answer with.
var (
	ErrDeployRunning = errors.New("an update is already running")
	ErrDeployNotSet  = errors.New("this host does not name the repository a build fetches")
)

const (
	errDeployInterrupted  = "the update stopped before it finished"
	errDeployStartTimeout = 30 * time.Second
)

// DeployConfig is what an update needs from the composition root.
type DeployConfig struct {
	Source string // the repository a build fetches, e.g. github:owner/repo; "" = builds off
	Socket string // the daemon's unix socket, for the health check
	Exe    string // the daemon binary that runs the update
}

// SetDeploy sets what the updates run with.
func (m *Module) SetDeploy(c DeployConfig) { m.dep = c }

// ── records ─────────────────────────────────────────────────────────────

// deployStore is the file of deploy records, newest first.
type deployStore struct{ path string }

func (s deployStore) load() []CoreDeploy {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil
	}
	var list []CoreDeploy
	if err := json.Unmarshal(data, &list); err != nil {
		log.Error("failed to parse the update records", "file", s.path, "error", err)
		return nil
	}
	for i := range list {
		list[i] = withSteps(list[i])
	}
	return list
}

// put writes d over the record with its id, or adds it as the newest.
func (s deployStore) put(d CoreDeploy) error {
	list := s.load()
	found := false
	for i := range list {
		if list[i].Id == d.Id {
			list[i], found = d, true
		}
	}
	if !found {
		list = append([]CoreDeploy{d}, list...)
	}
	if len(list) > keepDeploys {
		list = list[:keepDeploys]
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// ── daemon side ─────────────────────────────────────────────────────────

type deployState struct {
	mu       sync.Mutex // one start at a time
	notifyMu sync.Mutex // serializes deploy-notification dedup reads/writes
}

func (m *Module) deploys() deployStore {
	return deployStore{path: filepath.Join(m.dir, deployFile)}
}

// deployActive: the deploy's unit is running.
func (m *Module) deployActive(ctx context.Context) bool {
	res, _ := m.r.Run(ctx, cmdrunner.Cmd{Module: "sysupdates", Name: "systemctl", Args: []string{"is-active", deployUnit}, ExpectExit: []int{3, 4}})
	s := strings.TrimSpace(res.Stdout)
	return s == "active" || s == "activating"
}

// start records an operation of kind and starts it in the deploy unit, with
// extra arguments for its run.
func (m *Module) start(ctx context.Context, kind string, extra ...string) (CoreDeploy, error) {
	return m.startDirect(ctx, kind, extra...)
}

func (m *Module) startDirect(ctx context.Context, kind string, extra ...string) (CoreDeploy, error) {
	m.ds.mu.Lock()
	defer m.ds.mu.Unlock()
	if m.deployActive(ctx) {
		return CoreDeploy{}, ErrDeployRunning
	}
	now := m.now()
	var version string
	for i := 0; i+1 < len(extra); i++ {
		if extra[i] == "--version" {
			version = extra[i+1]
			break
		}
	}
	d := CoreDeploy{Id: now.UnixMilli(), Kind: kind, Version: version, Phase: "Starting", Steps: slices.Clone(deploySteps[kind]), Result: DeployRunning, StartedAt: now, FailedUnits: []string{}}
	st := m.deploys()
	if err := st.put(d); err != nil {
		return CoreDeploy{}, fmt.Errorf("recording the update: %w", err)
	}
	args := []string{
		"--unit=" + deployUnit, "--collect", "--no-block", "--quiet",
		"--description=Homelab core " + kind,
		"--setenv=PATH=" + os.Getenv("PATH"), "--setenv=HOME=/root",
		"--", m.dep.Exe, "core-deploy",
		"--id", strconv.FormatInt(d.Id, 10), "--kind", kind,
		"--source", m.dep.Source,
		"--socket", m.dep.Socket, "--state", st.path,
	}
	// A release server other than the default (the image check's) reaches
	// the download in its unit, and a build's job count the build.
	for _, k := range []string{releaseURLEnv, releaseKeyringEnv, buildJobsEnv} {
		if v := os.Getenv(k); v != "" {
			args = slices.Insert(args, 1, "--setenv="+k+"="+v)
		}
	}
	// A build writes gigabytes, and their page cache counts to the unit.
	// Above this it is reclaimed first, before it crowds out the stacks.
	// Nix's builds are not in this unit: core-deploy sends them to
	// nix-daemon (nixbuild.UseDaemon), and they run in its unit.
	if kind == KindBuild {
		args = slices.Insert(args, 1, "--property=MemoryHigh="+buildMemoryHigh)
	}
	args = append(args, extra...)
	rctx, cancel := context.WithTimeout(ctx, errDeployStartTimeout)
	defer cancel()
	if _, err := m.r.Run(rctx, cmdrunner.Cmd{Module: "sysupdates", Name: "systemd-run", Args: args}); err != nil {
		fin := m.now()
		d.Result, d.Reason, d.FinishedAt = DeployFailed, "the update could not be started: "+err.Error(), &fin
		_ = st.put(d)
		if m.notify != nil {
			ev := "core.update"
			if kind == KindBuild {
				ev = "host.rebuild"
			}
			if _, nerr := m.notify.Send(ctx, notifications.Message{
				Severity: notifications.Alert,
				Title:    "Host update could not start",
				Body:     d.Reason,
				Path:     deployUpdatesPath,
				Event:    ev,
				Key:      fmt.Sprintf("core-deploy:%d", d.Id),
				Code:     notifications.CodeHostUpdateNotStarted,
				Fields:   notifications.Fields{"error": err.Error()},
			}); nerr != nil && !errors.Is(nerr, notifications.ErrNoChannels) {
				log.Warn("update start failure notification not sent", "id", d.Id, "error", nerr)
			} else {
				markNotifiedID(m.dir, d.Id)
			}
		}
		return d, fmt.Errorf("starting the update: %w", err)
	}
	if m.notify != nil && kind == KindBuild && m.jobs == nil {
		if _, nerr := m.notify.Send(ctx, notifications.Message{
			Severity: notifications.Info,
			Title:    "OS Image build started",
			Body:     "Source: main",
			Path:     deployUpdatesPath,
			Event:    "host.rebuild",
			Key:      fmt.Sprintf("host-rebuild:%d", d.Id),
			Code:     notifications.CodeImageBuilding,
		}); nerr != nil && !errors.Is(nerr, notifications.ErrNoChannels) {
			log.Warn("build start notification not sent", "id", d.Id, "error", nerr)
		}
	}
	log.Info("core "+kind+" started", "id", d.Id)
	return d, nil
}

// recordInstant writes an already-finished deploy without launching a
// transient unit (used when Check now finds no newer release).
func (m *Module) recordInstant(ctx context.Context, kind, version, phase, result, reason string) (CoreDeploy, error) {
	m.ds.mu.Lock()
	defer m.ds.mu.Unlock()
	if m.deployActive(ctx) {
		return CoreDeploy{}, ErrDeployRunning
	}
	now := m.now()
	d := CoreDeploy{
		Id:          now.UnixMilli(),
		Kind:        kind,
		Version:     version,
		Phase:       phase,
		Result:      result,
		Reason:      reason,
		StartedAt:   now,
		FinishedAt:  &now,
		FailedUnits: []string{},
		Steps:       slices.Clone(deploySteps[kind]),
	}
	if err := m.deploys().put(d); err != nil {
		return CoreDeploy{}, fmt.Errorf("recording the update: %w", err)
	}
	return d, nil
}

// Deploys lists the update records, newest first. A record left running by
// an update that was killed is closed as interrupted.
func (m *Module) Deploys(ctx context.Context) []CoreDeploy {
	st := m.deploys()
	list := st.load()
	if len(list) > 0 && list[0].Result == DeployRunning &&
		m.now().Sub(list[0].StartedAt) > deployStartGrace && !m.deployActive(ctx) {
		// Read again: the deploy may have written its result while we asked.
		if list = st.load(); len(list) > 0 && list[0].Result == DeployRunning {
			fin := m.now()
			list[0].Result, list[0].Reason, list[0].FinishedAt = DeployInterrupted, errDeployInterrupted, &fin
			if err := st.put(list[0]); err != nil {
				log.Warn("could not close the interrupted update", "error", err)
			} else {
				m.notifyFinishedDeploys(ctx)
			}
		}
	}
	if list == nil {
		list = []CoreDeploy{}
	}
	return list
}

// Busy names the update running now, for the operator to see before a
// reboot interrupts it.
func (m *Module) Busy(ctx context.Context) []string {
	if !m.deployActive(ctx) {
		return nil
	}
	if list := m.deploys().load(); len(list) > 0 && list[0].Result == DeployRunning {
		return []string{"update: " + list[0].Kind + " (" + list[0].Phase + ")"}
	}
	return []string{"update"}
}
