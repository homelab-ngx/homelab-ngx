package sysupdates

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
)

// Job actions registered by the sysupdates feature. OS Image and Live Extension
// updates are registered as separate actions so each component is identified
// clearly in Jobs.
const (
	JobActionDownload  = "update.download"
	JobActionBuild     = "update.build"
	JobActionImage     = "update.image"
	JobActionExtension = "update.extension"
	JobActionInstall   = "update.install"
)

const hostUpdateLockKey = "host:update"

// UseJobs connects host downloads, builds, OS Image updates, and Live Extension
// updates to the durable Jobs queue. Routine release checks stay out of Jobs.
func (m *Module) UseJobs(j *jobs.Service) {
	m.ds.mu.Lock()
	m.jobs = j
	m.ds.mu.Unlock()
	if j == nil {
		return
	}
	m.registerJobHandlers(j)
}

func (m *Module) jobsService() *jobs.Service {
	m.ds.mu.Lock()
	j := m.jobs
	m.ds.mu.Unlock()
	return j
}

func (m *Module) registerJobHandlers(j *jobs.Service) {
	hostLock := func(_ context.Context, _ jobs.EnqueueRequest) ([]jobs.Lock, error) {
		return []jobs.Lock{{
			Key:        hostUpdateLockKey,
			WaitCode:   "host_update_busy",
			WaitDetail: "Waiting for another host update operation to finish.",
		}}, nil
	}

	register := func(action, kind string, cancellable bool, allowed []string) {
		var waitFn func(jobs.JobInitiator, map[string]any) *jobs.JobWait
		if kind == KindCoreUpdate || kind == KindInstall {
			waitFn = func(init jobs.JobInitiator, payload map[string]any) *jobs.JobWait {
				if !deployWaitForJobs(kind, init, payload) {
					return nil
				}
				return &jobs.JobWait{
					Code:   "update_hold",
					Detail: "Held while waiting for active jobs before host update.",
				}
			}
		}
		j.RegisterAction(action, jobs.ActionHandler{
			Feature:                 "updates",
			RequiredScope:           httpx.ScopeOperator,
			ReconcilePolicy:         jobs.ReconcileReconnect,
			CancellableWhileRunning: cancellable,
			Retryable:               true,
			DefaultSteps:            slices.Clone(deploySteps[kind]),
			AllowedPayloadKeys:      allowed,
			WaitForJobs:             waitFn,
			Validate: func(_ context.Context, req jobs.EnqueueRequest) error {
				return m.validateDeployRequest(kind, req.Payload)
			},
			Locks: hostLock,
			Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
				return m.runDeployJob(ctx, rc, kind)
			},
			Reconcile: func(ctx context.Context, job jobs.Job, _ map[string]any, rebooted bool) jobs.ReconcileDecision {
				return m.reconcileDeployJob(ctx, job, kind, rebooted)
			},
		})
	}

	register(JobActionDownload, KindDownload, true, []string{"version"})
	register(JobActionBuild, KindBuild, true, []string{"force"})
	register(JobActionImage, KindImageUpdate, false, []string{"reboot"})
	register(JobActionExtension, KindCoreUpdate, false, []string{"wait_for_jobs"})
	register(JobActionInstall, KindInstall, false, []string{"reboot", "wait_for_jobs"})
}

func deployWaitForJobs(kind string, init jobs.JobInitiator, payload map[string]any) bool {
	if kind != KindCoreUpdate && kind != KindInstall {
		return false
	}
	if init.Kind == jobs.InitiatorSchedule {
		return true
	}
	if v, ok := payload["wait_for_jobs"].(bool); ok {
		return v
	}
	return kind == KindCoreUpdate
}

func actionForKind(kind string) string {
	switch kind {
	case KindDownload:
		return JobActionDownload
	case KindBuild:
		return JobActionBuild
	case KindImageUpdate:
		return JobActionImage
	case KindCoreUpdate:
		return JobActionExtension
	default:
		return JobActionInstall
	}
}

func targetForKind(kind string) jobs.JobTarget {
	switch kind {
	case KindImageUpdate:
		return jobs.JobTarget{Kind: "os_image", ID: "os-image", Label: "OS Image"}
	case KindCoreUpdate:
		return jobs.JobTarget{Kind: "live_extension", ID: "live-extension", Label: "Live Extension"}
	case KindDownload:
		return jobs.JobTarget{Kind: "host", ID: "release", Label: "Release Download"}
	case KindBuild:
		return jobs.JobTarget{Kind: "host", ID: "build", Label: "OS Image & Live Extension"}
	default:
		return jobs.JobTarget{Kind: "host", ID: "release", Label: "Host Release"}
	}
}

func (m *Module) validateDeployRequest(kind string, payload map[string]any) error {
	if !m.image {
		return &jobs.ValidationError{Code: "not_image_host", Message: ErrNotImageHost.Error(), Status: 409}
	}
	if kind == KindBuild && m.dep.Source == "" {
		return &jobs.ValidationError{Code: "deploy_not_configured", Message: ErrDeployNotSet.Error(), Status: 409}
	}
	if kind == KindDownload {
		if v, _ := payload["version"].(string); v != "" && !releaseVersionRE.MatchString(v) {
			return &jobs.ValidationError{Code: "invalid_version", Message: ErrBadVersion.Error(), Status: 400}
		}
	}
	reboot, _ := payload["reboot"].(string)
	if reboot != "" && ((kind != KindImageUpdate && kind != KindInstall) || (reboot != "now" && !rebootAtRE.MatchString(reboot))) {
		return &jobs.ValidationError{Code: "invalid_reboot", Message: ErrBadReboot.Error(), Status: 400}
	}
	return nil
}

func (m *Module) enqueueDeployJob(ctx context.Context, kind, reboot, version string, force bool, waitForJobs *bool, init jobs.JobInitiator) (CoreDeploy, error) {
	payload := map[string]any{}
	switch kind {
	case KindDownload:
		if version != "" {
			payload["version"] = version
		}
	case KindBuild:
		if force {
			payload["force"] = true
		}
	case KindImageUpdate:
		if reboot != "" {
			payload["reboot"] = reboot
		}
	case KindCoreUpdate:
		if waitForJobs != nil {
			payload["wait_for_jobs"] = *waitForJobs
		} else {
			payload["wait_for_jobs"] = true
		}
	case KindInstall:
		if reboot != "" {
			payload["reboot"] = reboot
		}
		if waitForJobs != nil {
			payload["wait_for_jobs"] = *waitForJobs
		} else if init.Kind == jobs.InitiatorSchedule {
			payload["wait_for_jobs"] = true
		}
	}
	action := actionForKind(kind)
	j := m.jobsService()
	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature:   "updates",
		Action:    action,
		Target:    targetForKind(kind),
		Initiator: init,
		Links: jobs.JobLinks{
			FeaturePath: deployUpdatesPath,
			LogUnit:     deployUnit,
		},
		DedupeKey: action,
		Payload:   payload,
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return CoreDeploy{}, ErrDeployRunning
		}
		return CoreDeploy{}, unwrapDeployValidationError(err)
	}

	deployID := m.waitDeployRecordID(ctx, j, job.ID)
	jid := job.ID
	if deployID > 0 {
		for _, d := range m.Deploys(ctx) {
			if d.Id == deployID {
				d.JobId = &jid
				return d, nil
			}
		}
	}
	return CoreDeploy{
		Id:          job.ID,
		JobId:       &jid,
		Kind:        kind,
		Version:     version,
		Phase:       "Queued",
		Steps:       slices.Clone(deploySteps[kind]),
		Result:      DeployRunning,
		StartedAt:   job.CreatedAt,
		FailedUnits: []string{},
	}, nil
}

func (m *Module) waitDeployRecordID(ctx context.Context, j *jobs.Service, jobID int64) int64 {
	parseID := func(jb jobs.Job) int64 {
		if jb.Links.FeatureRecordKind == "core_deploy" && jb.Links.FeatureRecordID != "" {
			if n, err := strconv.ParseInt(jb.Links.FeatureRecordID, 10, 64); err == nil && n > 0 {
				return n
			}
		}
		return 0
	}
	cur, ch, cancel, err := j.SubscribeJob(ctx, jobID)
	if err != nil {
		return 0
	}
	defer cancel()
	if id := parseID(cur); id > 0 {
		return id
	}
	if cur.State.IsTerminal() || (cur.State == jobs.StateQueued && cur.Wait != nil && cur.Wait.Code != "") {
		return 0
	}
	deadline := time.NewTimer(250 * time.Millisecond)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-deadline.C:
			return 0
		case ev, ok := <-ch:
			if !ok {
				return 0
			}
			if ev.Job.ID != jobID {
				continue
			}
			if id := parseID(ev.Job); id > 0 {
				return id
			}
			if ev.Job.State.IsTerminal() || (ev.Job.State == jobs.StateQueued && ev.Job.Wait != nil && ev.Job.Wait.Code != "") {
				return 0
			}
		}
	}
}

func (m *Module) runDeployJob(ctx context.Context, rc *jobs.RunContext, kind string) jobs.RunResult {
	var extra []string
	switch kind {
	case KindDownload:
		if v, _ := rc.Payload["version"].(string); v != "" {
			extra = append(extra, "--version", v)
		}
	case KindBuild:
		if f, _ := rc.Payload["force"].(bool); f {
			extra = append(extra, "--force")
		}
	case KindImageUpdate, KindInstall:
		reboot, _ := rc.Payload["reboot"].(string)
		extra = append(extra, "--reboot", reboot)
	}

	d, err := m.startDirect(context.Background(), kind, extra...)
	if err != nil {
		if d.Id > 0 {
			_ = rc.BindFeatureRecord(context.Background(), "core_deploy", strconv.FormatInt(d.Id, 10))
		}
		code := "failed"
		if errors.Is(err, ErrDeployRunning) {
			code = "deploy_running"
		}
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: code,
			ErrorCode:   code,
			Error:       err.Error(),
		}
	}

	_ = rc.BindFeatureRecord(context.Background(), "core_deploy", strconv.FormatInt(d.Id, 10))
	_ = rc.SetLinks(context.Background(), jobs.JobLinks{
		FeatureRecordKind: "core_deploy",
		FeatureRecordID:   strconv.FormatInt(d.Id, 10),
		FeaturePath:       deployUpdatesPath,
		LogUnit:           deployUnit,
	})
	return m.followDeploy(ctx, rc, d.Id, kind)
}

func (m *Module) followDeploy(ctx context.Context, rc *jobs.RunContext, deployID int64, kind string) jobs.RunResult {
	pollEvery := m.deployPollEvery
	if pollEvery <= 0 {
		pollEvery = time.Second
	}
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()

	var lastStep string
	stagingLocked := false

	check := func() (jobs.RunResult, bool) {
		list := m.Deploys(context.Background())
		for _, d := range list {
			if d.Id != deployID {
				continue
			}
			if d.Step != "" && d.Step != lastStep {
				lastStep = d.Step
				if !stagingLocked && (kind == KindDownload || kind == KindBuild) && d.Step == StepPrepare {
					stagingLocked = true
					_ = rc.SetCancellable(context.Background(), false)
				}
				_ = rc.SetStep(context.Background(), d.Step)
				if len(d.Steps) > 0 {
					if idx := slices.Index(d.Steps, d.Step); idx >= 0 {
						tot := int64(len(d.Steps))
						_ = rc.SetProgress(context.Background(), &jobs.JobProgress{
							Kind:    jobs.ProgressSteps,
							Current: int64(idx + 1),
							Total:   &tot,
						})
					}
				}
			}
			if d.Result != DeployRunning {
				return m.deployRunResult(d), true
			}
			return jobs.RunResult{}, false
		}
		return jobs.RunResult{
			State:       jobs.StateUnknown,
			OutcomeCode: "unknown",
			ErrorCode:   "unknown",
			Error:       "host update record is no longer present",
		}, true
	}

	if res, done := check(); done {
		return res
	}

	for {
		select {
		case <-tick.C:
			if res, done := check(); done {
				return res
			}
		case <-ctx.Done():
			if !rc.CancelRequested() {
				// Daemon shutdown (including Live Extension restart): leave the
				// transient unit and job Running so the restarted daemon adopts it.
				return jobs.RunResult{}
			}
			_, _ = m.r.Run(context.Background(), cmdrunner.Cmd{
				Module: "sysupdates", Name: "systemctl", Args: []string{"stop", deployUnit},
			})
			// Give the stopped unit a moment to close its record, then confirm canceled.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if res, done := check(); done {
					if res.State == jobs.StateInterrupted || res.State == jobs.StateFailed {
						res.State = jobs.StateCanceled
						res.OutcomeCode = "canceled"
						res.ErrorCode = "canceled"
						res.Error = "Canceled by request."
					}
					return res
				}
				time.Sleep(50 * time.Millisecond)
			}
			return jobs.RunResult{
				State:       jobs.StateCanceled,
				OutcomeCode: "canceled",
				ErrorCode:   "canceled",
				Error:       "Canceled by request.",
			}
		}
	}
}

func (m *Module) deployRunResult(d CoreDeploy) jobs.RunResult {
	var stepPtr *string
	if d.Step != "" {
		st := d.Step
		stepPtr = &st
	}
	var prog *jobs.JobProgress
	if len(d.Steps) > 0 {
		tot := int64(len(d.Steps))
		cur := tot
		if d.Result != DeployHealthy {
			if idx := slices.Index(d.Steps, d.Step); idx >= 0 {
				cur = int64(idx + 1)
			}
		}
		prog = &jobs.JobProgress{Kind: jobs.ProgressSteps, Current: cur, Total: &tot}
	}
	links := &jobs.JobLinks{
		FeatureRecordKind: "core_deploy",
		FeatureRecordID:   strconv.FormatInt(d.Id, 10),
		FeaturePath:       deployUpdatesPath,
		LogUnit:           deployUnit,
	}

	// Verify both active versions after restart or fallback when an update finishes.
	if m.image && (d.Kind == KindCoreUpdate || d.Kind == KindImageUpdate || d.Kind == KindInstall) {
		_, _ = m.ImageStatus(context.Background())
	}

	switch d.Result {
	case DeployHealthy:
		outcome := DeployHealthy
		if d.Unchanged {
			outcome = "unchanged"
		}
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: outcome,
			Step:        stepPtr,
			Progress:    prog,
			Links:       links,
		}
	case DeployRolledBack:
		return jobs.RunResult{
			State:       jobs.StateRolledBack,
			OutcomeCode: DeployRolledBack,
			Step:        stepPtr,
			Progress:    prog,
			ErrorCode:   DeployRolledBack,
			Error:       d.Reason,
			Links:       links,
		}
	case DeployBuildFailed:
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: DeployBuildFailed,
			Step:        stepPtr,
			Progress:    prog,
			ErrorCode:   DeployBuildFailed,
			Error:       d.Reason,
			Links:       links,
		}
	case DeployInterrupted:
		msg := d.Reason
		if msg == "" {
			msg = errDeployInterrupted
		}
		return jobs.RunResult{
			State:       jobs.StateInterrupted,
			OutcomeCode: DeployInterrupted,
			Step:        stepPtr,
			Progress:    prog,
			ErrorCode:   DeployInterrupted,
			Error:       msg,
			Links:       links,
		}
	default:
		msg := d.Reason
		if msg == "" {
			msg = "host update failed"
		}
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: DeployFailed,
			Step:        stepPtr,
			Progress:    prog,
			ErrorCode:   DeployFailed,
			Error:       msg,
			Links:       links,
		}
	}
}

func (m *Module) reconcileDeployJob(ctx context.Context, job jobs.Job, kind string, rebooted bool) jobs.ReconcileDecision {
	var deployID int64
	if job.Links.FeatureRecordKind == "core_deploy" && job.Links.FeatureRecordID != "" {
		deployID, _ = strconv.ParseInt(job.Links.FeatureRecordID, 10, 64)
	}
	if deployID > 0 {
		list := m.Deploys(ctx)
		for _, d := range list {
			if d.Id != deployID {
				continue
			}
			if d.Result != DeployRunning {
				return jobs.ReconcileDecision{
					Action: jobs.ReconcileActionFinish,
					Result: m.deployRunResult(d),
				}
			}
			if !rebooted && m.deployActive(ctx) {
				// Surviving transient host deploy unit: adopt without duplicating!
				return jobs.ReconcileDecision{
					Action: jobs.ReconcileActionAdopt,
					Attach: func(attachCtx context.Context, rc *jobs.RunContext) jobs.RunResult {
						return m.followDeploy(attachCtx, rc, deployID, kind)
					},
				}
			}
			// Unit is gone (or host rebooted while record was still running):
			// close the deploy record as interrupted so feature and job agree.
			fin := m.now()
			msg := "Interrupted by daemon restart."
			if rebooted {
				msg = "Interrupted by host reboot."
			}
			d.Result, d.Reason, d.FinishedAt = DeployInterrupted, msg, &fin
			_ = m.deploys().put(d)
			return jobs.ReconcileDecision{
				Action:    jobs.ReconcileActionInterrupt,
				ErrorCode: "interrupted",
				Error:     msg,
			}
		}
	}
	msg := "Interrupted by daemon restart."
	if rebooted {
		msg = "Interrupted by host reboot."
	}
	return jobs.ReconcileDecision{
		Action:    jobs.ReconcileActionInterrupt,
		ErrorCode: "interrupted",
		Error:     msg,
	}
}

func unwrapDeployValidationError(err error) error {
	var ve *jobs.ValidationError
	if errors.As(err, &ve) {
		switch ve.Code {
		case "not_image_host":
			return ErrNotImageHost
		case "deploy_not_configured":
			return ErrDeployNotSet
		case "invalid_reboot":
			return ErrBadReboot
		case "invalid_version":
			return ErrBadVersion
		}
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p
	}
	return err
}

func formatVersionLabel(s VersionState) string {
	switch s {
	case VersionActive:
		return "Active"
	case VersionStaged:
		return "Staged"
	case VersionPendingReboot:
		return "Pending reboot"
	case VersionPendingRestart:
		return "Pending restart"
	case VersionFallback:
		return "Fallback"
	case VersionFailed:
		return "Failed"
	default:
		return "Unknown"
	}
}

// DisplayLabel returns the product-language label for s.
func (s VersionState) DisplayLabel() string { return formatVersionLabel(s) }

func (m *Module) verifiedRunningCore() string {
	if m.runningCore != nil {
		if v := strings.TrimSpace(m.runningCore()); v != "" && v != "dev" {
			return v
		}
	}
	return ""
}

// deferredExtensionCandidate reports whether the newest staged Live Extension
// is deferred until the host boots the pending OS Image (either because a
// combined install stopped at StepInstall for that target boot image, or
// because the staged extension requires a newer OS Image than the active one).
func (m *Module) deferredExtensionCandidate(ctx context.Context, st ImageStatus, cand string) bool {
	if !st.PendingReboot || cand == "" {
		return false
	}
	// 1. Check whether the latest deploy record was a combined install that
	// deferred Live Extension activation for the selected boot target.
	if list := m.deploys().load(); len(list) > 0 {
		d := list[0]
		if d.Kind == KindInstall && d.Result == DeployHealthy && d.Step == StepInstall && !d.Unchanged {
			target := st.Oneshot
			if target == "" {
				target = st.Default
			}
			for _, img := range st.Installed {
				if img.State == "bad" || (target != "" && img.Version != target) {
					continue
				}
				if img.Version == d.Version && img.Version != st.Booted && (img.State == "pending" || img.State == "good") {
					return true
				}
				break
			}
		}
	}
	// 2. Also check whether the staged Live Extension requires a newer OS Image
	// than the currently booted one.
	if m.r != nil {
		x := &deployRun{r: m.r}
		if need := x.coreWaits(ctx); need.core == cand {
			return true
		}
	}
	return false
}

func (m *Module) populateComponentVersions(ctx context.Context, st *ImageStatus) {
	// ── OS Image versions ────────────────────────────────────────────────
	var imgVersions []ComponentVersion
	seenImg := map[string]bool{}
	bootedIdx := slices.IndexFunc(st.Installed, func(v ImageVersion) bool {
		return v.Version == st.Booted || v.State == "booted"
	})
	for i, v := range st.Installed {
		seenImg[v.Version] = true
		cv := ComponentVersion{Version: v.Version}
		switch {
		case v.Version == st.Booted || v.State == "booted":
			cv.State = VersionActive
		case v.State == "pending":
			cv.State = VersionPendingReboot
			cv.TriesLeft = v.TriesLeft
		case v.State == "good":
			if st.PendingReboot && bootedIdx >= 0 && i < bootedIdx {
				cv.State = VersionPendingReboot
			} else if (st.Oneshot != "" && v.Version == st.Oneshot) || (st.Default != "" && v.Version == st.Default && v.Version != st.Booted) {
				cv.State = VersionPendingReboot
			} else {
				cv.State = VersionFallback
			}
		case v.State == "bad":
			cv.State = VersionFailed
		default:
			cv.State = VersionUnknown
		}
		imgVersions = append(imgVersions, cv)
	}
	if st.Booted != "" && !seenImg[st.Booted] {
		seenImg[st.Booted] = true
		imgVersions = append([]ComponentVersion{{Version: st.Booted, State: VersionActive}}, imgVersions...)
	}
	for _, v := range st.Available {
		if !seenImg[v] {
			seenImg[v] = true
			imgVersions = append(imgVersions, ComponentVersion{Version: v, State: VersionStaged})
		}
	}
	if imgVersions == nil {
		imgVersions = []ComponentVersion{}
	}
	st.Versions = imgVersions

	// ── Live Extension versions ──────────────────────────────────────────
	running := m.verifiedRunningCore()
	if running == "" {
		running = st.Core.Active
	}
	st.Core.Running = running

	selected := st.Core.Active
	if selected != "" && running != "" && selected != running {
		st.Core.PendingRestart = selected
	}

	failedSet := map[string]bool{}
	var failedList []string
	for _, f := range coreFailed() {
		if f != "" && !failedSet[f] {
			failedSet[f] = true
			failedList = append(failedList, f)
		}
	}
	if st.Core.FellBackFrom != "" && !failedSet[st.Core.FellBackFrom] {
		failedSet[st.Core.FellBackFrom] = true
		failedList = append(failedList, st.Core.FellBackFrom)
	}
	st.Core.Failed = failedList

	if st.PendingReboot && len(st.Core.Available) > 0 && !failedSet[st.Core.Available[0]] {
		if m.deferredExtensionCandidate(ctx, *st, st.Core.Available[0]) {
			st.Core.PendingReboot = st.Core.Available[0]
		}
	}

	var coreVersions []ComponentVersion
	seenCore := map[string]bool{}
	addCore := func(v string, state VersionState) {
		if v == "" || seenCore[v] {
			return
		}
		seenCore[v] = true
		coreVersions = append(coreVersions, ComponentVersion{Version: v, State: state})
	}
	addCore(running, VersionActive)
	addCore(st.Core.PendingRestart, VersionPendingRestart)
	addCore(st.Core.PendingReboot, VersionPendingReboot)
	for _, v := range st.Core.Available {
		if failedSet[v] {
			addCore(v, VersionFailed)
		} else {
			addCore(v, VersionStaged)
		}
	}
	activeIdx := slices.Index(st.Core.Installed, selected)
	for i, v := range st.Core.Installed {
		if seenCore[v] {
			continue
		}
		switch {
		case failedSet[v]:
			addCore(v, VersionFailed)
		case running != "" && compareVersions(v, running) < 0:
			addCore(v, VersionFallback)
		case activeIdx >= 0 && i > activeIdx:
			addCore(v, VersionFallback)
		default:
			addCore(v, VersionUnknown)
		}
	}
	for _, f := range failedList {
		addCore(f, VersionFailed)
	}
	if coreVersions == nil {
		coreVersions = []ComponentVersion{}
	}
	st.Core.Versions = coreVersions
}
