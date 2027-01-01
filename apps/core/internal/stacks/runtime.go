package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/iets"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/journal"
	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// Notifier tells the operator about a stack that rolled back or did not
// start (*notifications.Notifier).
type Notifier interface {
	Send(ctx context.Context, m notifications.Message) (string, error)
	// Report and Resolve open and close a problem the operator is reminded
	// of until it is gone.
	Report(ctx context.Context, p notifications.Problem) (notifications.Result, error)
	Resolve(ctx context.Context, key string) (notifications.Result, error)
	OpenProblems(ctx context.Context) ([]notifications.ProblemState, error)
}

// problemKey is the key of a stack's "unhealthy" problem.
func problemKey(name string) string { return "stack:" + name }

// Operation kinds.
const (
	opStart        = "start"
	opStop         = "stop"
	opRestart      = "restart"
	opUpdate       = "update"
	opRollback     = "rollback"
	opRestore      = "restore"
	opPreviousCopy = "previous_copy"
	opResetAppData = "reset_app_data"
)

// errStartCancelled is a start's error when a stop ended its health wait.
var errStartCancelled = errors.New("canceled by stop")

// operation is one start, stop, restart, update or rollback of a stack. They take
// minutes (a build, a boot, a health check), so they run in the background
// and the API reports the latest one per stack.
type operation struct {
	// stack is the stack the operation is on.
	stack string
	kind  string
	phase string
	// steps are the steps the operation goes through and step the one it
	// is on: what the API reports of its progress. undoing: it is going
	// back after a failure, and stays on the step that failed.
	steps    []StackStep
	step     StackStep
	undoing  bool
	started  time.Time
	finished time.Time
	err      string
	done     chan struct{}
	// cancelWait stops waitHealthy while start is waiting for health; guarded by s.mu.
	cancelWait context.CancelFunc
	// attempt is the stack_updates row of an install, update or rollback;
	// 0 for anything else. result overrides the outcome finish derives.
	attempt int64
	result  string
	log     BuildLog
	// nix follows the build while it runs; nil otherwise.
	nix *nixbuild.Build
	// Commands iets handed to Nix, or nil if no build was started.
	nixFallbacks []string
	// check: the monitor holds the slot for a health check, not for work
	// the operator would miss.
	check bool
	// jobID is the durable Jobs ID tracking this operation, or 0 for non-job ops.
	jobID int64
	// ownJob: the job is this operation alone, not a group of stacks. The job
	// is then the record of when it ran and how it ended; ended is the job
	// once it is over.
	ownJob bool
	// cleanup: the job is ending; what is left does not change the stack.
	cleanup      bool
	ended        *jobs.Job
	onAttempt    func(int64)
	beforeCommit func(context.Context) error
	onProgress   func(steps []StackStep, step StackStep, build *StackBuildProgress, force bool)
	// forced: an update the user forced restarts the container even when a
	// switch in place would do. It is not stored: an update that a daemon
	// restart interrupts is finished by resume, which switches in place.
	forced      bool
	resumed     bool
	resumedStep string
}

func (s *Service) beginLocked(name, kind string, check bool) (*operation, error) {
	if s.goingDown {
		return nil, shuttingDown()
	}
	if o := s.ops[name]; o != nil && o.finished.IsZero() {
		return nil, httpx.Conflict("busy", "stack %q is busy with a %s (%s)", name, o.kind, o.phase)
	}
	o := &operation{stack: name, kind: kind, phase: "starting", started: s.now(), done: make(chan struct{}), check: check}
	s.ops[name] = o
	return o, nil
}

// begin registers an operation on the stack, or refuses when one is running.
func (s *Service) begin(ctx context.Context, name, kind string) (*operation, error) {
	s.waitCleanup(ctx, name)
	return s.beginNow(name, kind)
}

// beginNow is begin for a caller that goes on with other stacks: it refuses
// during a cleanup too.
func (s *Service) beginNow(name, kind string) (*operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.beginLocked(name, kind, false)
}

// waitCleanup waits while the stack's last operation has ended its job and only
// removes old generations: to whoever followed the job, the stack is free.
func (s *Service) waitCleanup(ctx context.Context, name string) {
	s.mu.Lock()
	o := s.ops[name]
	wait := o != nil && o.cleanup && o.finished.IsZero()
	s.mu.Unlock()
	if !wait {
		return
	}
	select {
	case <-o.done:
	case <-ctx.Done():
	}
}

// beginCheck takes the stack's operation slot for a short check or lock and
// returns a release function that restores the previous operation.
func (s *Service) beginCheck(name string) (*operation, func(), error) {
	s.mu.Lock()
	last := s.ops[name]
	o, err := s.beginLocked(name, opStart, true)
	s.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	giveBack := func() {
		s.mu.Lock()
		if last != nil {
			s.ops[name] = last
		} else {
			delete(s.ops, name)
		}
		s.mu.Unlock()
		close(o.done)
	}
	return o, giveBack, nil
}

// waitOp waits for any current operation on name to finish, or returns
// ctx.Err() if ctx is cancelled first.
func (s *Service) waitOp(ctx context.Context, name string) error {
	s.mu.Lock()
	o := s.ops[name]
	s.mu.Unlock()
	if o == nil {
		return nil
	}
	select {
	case <-o.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) phase(o *operation, format string, a ...any) {
	s.mu.Lock()
	o.phase = fmt.Sprintf(format, a...)
	o.log.Line(s.now().Format("15:04:05 ") + o.phase)
	phase, check := o.phase, o.check
	s.mu.Unlock()
	// A health check holds the slot of an operation without being one.
	if !check {
		s.event(o.stack, journal.Info, "%s: %s", o.kind, phase)
	}
}

// plan sets the steps an operation goes through; it starts on the first.
// The first plan stands: a start run to finish another operation keeps
// that operation's steps. replan gives it other steps and keeps its place.
func (s *Service) plan(o *operation, steps ...StackStep) {
	s.mu.Lock()
	if len(o.steps) > 0 {
		s.mu.Unlock()
		return
	}
	o.steps, o.step = steps, steps[0]
	onProg := o.onProgress
	cpSteps := slices.Clone(o.steps)
	curStep := o.step
	s.mu.Unlock()
	if onProg != nil {
		onProg(cpSteps, curStep, nil, true)
	}
}

func (s *Service) replan(o *operation, steps ...StackStep) {
	s.mu.Lock()
	o.steps = steps
	onProg := o.onProgress
	cpSteps := slices.Clone(o.steps)
	curStep := o.step
	s.mu.Unlock()
	if onProg != nil {
		onProg(cpSteps, curStep, nil, true)
	}
}

// at moves an operation to one of its steps. A step it does not have is
// not an error: the same code runs for operations with other steps.
func (s *Service) at(o *operation, step StackStep) {
	s.mu.Lock()
	if o.undoing || !slices.Contains(o.steps, step) {
		s.mu.Unlock()
		return
	}
	o.step = step
	onProg := o.onProgress
	cpSteps := slices.Clone(o.steps)
	s.mu.Unlock()
	if onProg != nil {
		onProg(cpSteps, step, nil, true)
	}
}

// StackField is the journal field an entry about a stack carries: its name.
const StackField = "HOMELAB_STACK"

// EventLogID is the Logs page's id for a stack's own log.
func EventLogID(stack string) string { return stack + ".stack" }

// EventLogMatches are the journalctl matches of a stack's own log in the
// host's journal: what its container printed, what systemd said of its
// unit, and the daemon's events.
func EventLogMatches(stack string) []string {
	unit := unitName(stack)
	return []string{"_SYSTEMD_UNIT=" + unit, "+", "UNIT=" + unit, "+", StackField + "=" + stack}
}

// event writes what the daemon does with a stack to the journal, under the
// stack's name. The Logs page shows it with the container's own lines, so
// a stack that is stopped or does not start says why.
func (s *Service) event(stack string, priority int, format string, a ...any) {
	if s.journal == nil || stack == "" {
		return
	}
	msg := fmt.Sprintf(format, a...)
	if err := s.journal(priority, msg, map[string]string{StackField: stack, "SYSLOG_IDENTIFIER": "homelab-stack"}); err != nil {
		s.log.Debug("stack event not written to the journal", "stack", stack, "event", msg, "error", err)
	}
}

func (s *Service) finish(name string, o *operation, err error) {
	if err != nil && !o.ownJob {
		s.logf(o, "error: %v", err)
	}
	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	s.endAttempt(bg, o, err)
	if o.kind == opStart || o.kind == opUpdate || o.kind == opRollback {
		s.tidy(bg, name, o.kind)
	}
	// A new build is measured at once; a start, only when the stack has
	// never been (its install).
	if err == nil && (o.kind == opUpdate || o.kind == opRollback || (o.kind == opStart && s.diskDue(name))) {
		s.measureDiskSoon(name)
	}
	if err == nil && (o.kind == opStart || o.kind == opUpdate || o.kind == opRollback) {
		s.resolveBootProblemIfRecovered(bg, name)
	}
	s.mu.Lock()
	o.finished = s.now()
	// What the units were before the operation says nothing of them now.
	s.unitsAt = time.Time{}
	if err != nil {
		o.err = err.Error()
	}
	s.mu.Unlock()
	close(o.done)
	if !o.check {
		if err != nil {
			s.event(name, journal.Err, "%s failed: %v", o.kind, err)
		} else {
			s.event(name, journal.Info, "%s done: %s", o.kind, o.phase)
		}
	}
	if err != nil {
		s.log.Error("stack operation failed", "stack", name, "operation", o.kind, "phase", o.phase, "error", err)
	} else {
		s.log.Info("stack operation finished", "stack", name, "operation", o.kind, "result", o.phase)
	}
}

// operationView is the stack's running or last operation. One with a job of
// its own takes its times and its error from the job, so it ends with the
// outcome the job and the update history have. It is over once the job has
// ended and the stack is free for the next one.
func (s *Service) operationView(ctx context.Context, name string) *StackOperation {
	s.mu.Lock()
	o := s.ops[name]
	if o == nil {
		s.mu.Unlock()
		return nil
	}
	var job *jobs.Job
	if o.ownJob {
		if job = o.ended; job == nil {
			id := o.jobID
			s.mu.Unlock()
			j, err := s.jobs.Get(ctx, id)
			if !errors.Is(err, jobs.ErrNotFound) {
				// A job that cannot be read is not known to be over.
				job = &j
			}
			s.mu.Lock()
			if job != nil && job.State.IsTerminal() {
				o.ended = job
			}
		}
	}
	defer s.mu.Unlock()
	v := &StackOperation{Kind: StackOperationKind(o.kind), Phase: o.phase, StartedAt: o.started, Error: o.err, Step: o.step, Steps: slices.Clone(o.steps)}
	if o.jobID != 0 {
		id := o.jobID
		v.JobId = &id
	}
	if o.nixFallbacks != nil {
		v.Nix = &StackOperationNix{Client: iets.Name, CPULimit: s.host.NixCPULimit, Fallbacks: slices.Clone(o.nixFallbacks)}
	}
	if !o.finished.IsZero() {
		t := o.finished
		v.FinishedAt = &t
	} else if o.nix != nil {
		v.Build = o.nix.View()
	}
	if job != nil {
		v.FinishedAt, v.Error = nil, ""
		if job.State.IsTerminal() && !o.finished.IsZero() {
			v.FinishedAt = job.FinishedAt
			if job.Error != nil {
				v.Error = job.Error.Message
			}
		}
	}
	return v
}

// launch checks that the stack exists, registers the operation and runs fn
// in the background. The answer is the stack with the operation on it.
func (s *Service) launch(ctx context.Context, name, kind string, check func(store.Stack) error, fn func(context.Context, *operation) error) (Stack, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	if check != nil {
		if err := check(r); err != nil {
			return Stack{}, err
		}
	}
	o, err := s.begin(ctx, name, kind)
	if err != nil {
		return Stack{}, err
	}
	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	go func() { s.finish(name, o, fn(bg, o)) }()
	return s.Get(ctx, name)
}

func notApproved(name string) *httpx.Problem {
	return httpx.Conflict("not_approved", "stack %q has no approved commit; approve it first", name)
}

func (s *Service) readyToRun(ctx context.Context, r store.Stack) error {
	if err := s.invalid(ctx, r); err != nil {
		return err
	}
	if _, err := s.stateDirWrite(ctx, r.Name); err != nil {
		return err
	}
	if s.frozen(ctx, r.Name) {
		return stackFrozen(r.Name)
	}
	return nil
}

func (s *Service) startCheck(ctx context.Context, name string) func(store.Stack) error {
	return func(r store.Stack) error {
		if err := s.readyToRun(ctx, r); err != nil {
			return err
		}
		if r.Generation == 0 && r.ApprovedRev == "" {
			return notApproved(name)
		}
		if r.Generation == 0 {
			if err := s.variablesGate(r); err != nil {
				return err
			}
			return s.disabledGate(r)
		}
		// Here too, not only in start: a restart or a reset must not stop
		// what it cannot start again.
		if err := s.profileGate(name, r.Generation); err != nil {
			return err
		}
		m, err := s.runningManifest(ctx, r)
		if err != nil {
			return err
		}
		return s.misfitGate(name, m)
	}
}

// Start boots the stack on its current generation, building the approved
// commit first when nothing is built.
func (s *Service) Start(ctx context.Context, name string) (Stack, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return Stack{}, err
	}
	// Only a first start that builds the stack (Generation == 0) is an
	// install tracked in Jobs; ordinary single-stack starts stay on the
	// stack page.
	if r.Generation == 0 {
		st, _, err := s.enqueueStackJob(ctx, JobActionInstall, name, nil, jobs.JobInitiator{})
		return st, err
	}
	return s.launch(ctx, name, opStart, s.startCheck(ctx, name),
		func(ctx context.Context, o *operation) error { return s.start(ctx, o, name) })
}

// Restart halts the stack container (without clearing want_running) and starts
// it again so changed binds, variables, or tokens take effect.
func (s *Service) Restart(ctx context.Context, name string) (Stack, error) {
	return s.launch(ctx, name, opRestart, s.startCheck(ctx, name),
		func(ctx context.Context, o *operation) error { return s.restart(ctx, o, name) })
}

func (s *Service) restart(ctx context.Context, o *operation, name string) error {
	if s.isRunning(ctx, name) {
		s.phase(o, "stopping the container")
		if err := s.halt(ctx, name); err != nil {
			return err
		}
		if !s.isStopped(ctx, name) {
			return errors.New("the container is still running")
		}
	}
	return s.start(ctx, o, name)
}

// Stop shuts the stack down and takes its routes and rules away. If a start or
// restart is waiting for the stack to be healthy, Stop cancels that wait first.
func (s *Service) Stop(ctx context.Context, name string) (Stack, error) {
	if _, err := s.row(ctx, name); err != nil {
		return Stack{}, err
	}
	for {
		s.waitCleanup(ctx, name)
		s.mu.Lock()
		if s.goingDown {
			s.mu.Unlock()
			return Stack{}, shuttingDown()
		}
		o := s.ops[name]
		if o == nil || !o.finished.IsZero() {
			s.mu.Unlock()
			break
		}
		if (o.kind != opStart && o.kind != opRestart) || o.cancelWait == nil {
			err := httpx.Conflict("busy", "stack %q is busy with a %s (%s)", name, o.kind, o.phase)
			s.mu.Unlock()
			return Stack{}, err
		}
		cancel, done := o.cancelWait, o.done
		o.cancelWait = nil
		s.mu.Unlock()

		// Flip want_running to 0 while the start still holds the slot, so the
		// monitor cannot restart the stack in the gap before stop begins.
		if err := s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: name, Want: 0}); err != nil {
			s.mu.Lock()
			if s.ops[name] == o && o.finished.IsZero() {
				o.cancelWait = cancel
			}
			s.mu.Unlock()
			return Stack{}, err
		}
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			return Stack{}, ctx.Err()
		}
	}
	return s.launch(ctx, name, opStop, nil,
		func(ctx context.Context, o *operation) error { return s.stop(ctx, o, name) })
}

// Update builds the approved commit and switches the stack to it. An
// unhealthy result is rolled back.
func (s *Service) Update(ctx context.Context, name string) (Stack, error) {
	st, _, err := s.enqueueStackJob(ctx, JobActionUpdate, name, nil, jobs.JobInitiator{})
	return st, err
}

// ForceUpdate is Update for a stack that may already run the approved
// commit: it builds that commit again and restarts a running container. The
// other checks of Update hold.
func (s *Service) ForceUpdate(ctx context.Context, name string) (Stack, error) {
	st, _, err := s.enqueueStackJob(ctx, JobActionUpdate, name, map[string]any{"force": true}, jobs.JobInitiator{})
	return st, err
}

const updateUpToDate = "up_to_date"

func (s *Service) updateCheck(ctx context.Context, name string, force bool) func(store.Stack) error {
	return func(r store.Stack) error {
		if err := s.readyToRun(ctx, r); err != nil {
			return err
		}
		if r.ApprovedRev == "" {
			return notApproved(name)
		}
		if err := s.variablesGate(r); err != nil {
			return err
		}
		if err := s.disabledGate(r); err != nil {
			return err
		}
		if force {
			return nil
		}
		if g, err := s.generation(ctx, r); err != nil {
			return err
		} else if g != nil && !pending(r, *g) && s.profileGate(name, g.ID) == nil {
			return httpx.Conflict(updateUpToDate, "stack %q already runs the approved commit %s", name, r.ApprovedRev)
		}
		return nil
	}
}

func (s *Service) rollbackCheck(ctx context.Context, name string, to int64) func(store.Stack) error {
	return func(r store.Stack) error {
		if err := s.readyToRun(ctx, r); err != nil {
			return err
		}
		_, err := s.target(ctx, r, to)
		return err
	}
}

// Rollback switches the stack to generation to, or to the generation before
// the current one when to is 0.
func (s *Service) Rollback(ctx context.Context, name string, to int64) (Stack, error) {
	var extra map[string]any
	if to != 0 {
		extra = map[string]any{"generation": to}
	}
	st, _, err := s.enqueueStackJob(ctx, JobActionRollback, name, extra, jobs.JobInitiator{})
	return st, err
}

// target is the generation a rollback goes to: to, or the previous one.
func (s *Service) target(ctx context.Context, r store.Stack, to int64) (store.StackGeneration, error) {
	if to == 0 {
		return s.previous(ctx, r)
	}
	unavailable := func(why string) error {
		return httpx.Conflict("generation_unavailable", "stack %q cannot go back to generation %d: %s", r.Name, to, why)
	}
	if to == r.Generation {
		return store.StackGeneration{}, unavailable("it is the current one")
	}
	g, err := s.st.Queries().GetStackGeneration(ctx, store.GetStackGenerationParams{Stack: r.Name, ID: to})
	if errors.Is(err, sql.ErrNoRows) {
		return store.StackGeneration{}, unavailable("it was never built")
	}
	if err != nil {
		return store.StackGeneration{}, err
	}
	if g.Failed != 0 {
		return store.StackGeneration{}, unavailable("it was rolled back from as unhealthy")
	}
	return g, nil
}

// metaBoot is the boot the stacks' autostart was last applied in.
const metaBoot = "stacks_boot_id"

// applyAutostart, on the daemon's first start in a boot, sets each stack to
// run when it starts at boot. A daemon restarted within the same boot (an
// update of the core) leaves the stacks as the operator left them, a frozen
// one frozen. It returns the current boot ID and whether this is the first
// start in that boot.
func (s *Service) applyAutostart(ctx context.Context) (string, bool) {
	boot := s.bootID()
	if boot == "" {
		return "", false
	}
	last, _, err := s.st.Meta(ctx, metaBoot)
	if err != nil {
		s.log.Warn("cannot read the boot autostart was applied in", "error", err)
		return boot, false
	}
	if last == boot {
		return boot, false
	}
	if err := s.st.Queries().ApplyStackAutostart(ctx); err != nil {
		s.log.Warn("cannot apply the stacks' autostart", "error", err)
		return boot, false
	}
	if err := s.st.SetMeta(ctx, metaBoot, boot); err != nil {
		s.log.Warn("cannot record the boot autostart was applied in", "error", err)
	}
	s.log.Info("applied the stacks' autostart for this boot")
	return boot, true
}

func readBootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// UpdateAll updates, one after another in the background, every installed
// stack whose approved commit is not the one it runs and whose required
// variables all have values. A stack waiting for approval has an older
// approved commit, so it is not among them. It returns the stacks it will update, in order.
func (s *Service) UpdateAll(ctx context.Context) ([]string, error) {
	res, err := s.UpdateAllWithJob(ctx, nil)
	if err != nil {
		return nil, err
	}
	return res.Queued, nil
}

// quietUpdate updates one stack without asking and waits for the update to end.
func (s *Service) quietUpdate(ctx context.Context, name string) {
	_, job, err := s.enqueueStackJob(ctx, JobActionUpdate, name, nil,
		jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "quiet-updates"})
	if err != nil {
		s.log.Warn("quiet update: stack not updated", "stack", name, "error", err)
		return
	}
	s.waitJobDone(ctx, job.ID)
}

// SetRecoveryReady registers a callback invoked once StartWanted finishes
// closing interrupted stack attempts and resuming interrupted operations.
func (s *Service) SetRecoveryReady(fn func()) {
	s.mu.Lock()
	s.recoveryReady = fn
	s.mu.Unlock()
}

func (s *Service) signalRecoveryReady() {
	s.recoveryOnce.Do(func() {
		s.mu.Lock()
		fn := s.recoveryReady
		s.mu.Unlock()
		if fn != nil {
			fn()
		}
	})
}

// StartWanted starts every stack the operator left running, and finishes
// any install or update the last daemon was interrupted in. The daemon calls
// it once at startup, after the pools are mounted: after a reboot it boots
// the stacks, after a daemon restart it finds them running and only puts
// their rules and routes back. It also makes ctx the lifetime of later
// operations.
func (s *Service) StartWanted(ctx context.Context) {
	defer s.signalRecoveryReady()
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	if err := s.st.Queries().InterruptStackUpdates(ctx, s.now().UnixMilli()); err != nil {
		s.log.Warn("cannot close interrupted stack attempts", "error", err)
	}
	boot, newBoot := s.applyAutostart(ctx)
	s.CheckStateProblems(ctx)
	go s.backfillOwnNixpkgs(ctx)
	// Before any stack is started or connected; a stack that cannot have
	// its link to itself fails at its own start (prepare).
	if err := s.ownLinks(ctx); err != nil {
		s.log.Warn("networkd may still configure the stacks' links", "error", err)
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Error("cannot list stacks to start", "error", err)
		return
	}
	// Finish interrupted installs/updates first so startup recovery completes
	// before Jobs dispatches queued stack work.
	for _, r := range rows {
		if r.OpKind == "" {
			continue
		}
		loc := s.resolveState(ctx, r.Name)
		if loc.Status != stateOK {
			s.event(r.Name, journal.Warning, "not resuming %s: storage is %s", r.OpKind, loc.Status)
			continue
		}
		if o, err := s.begin(ctx, r.Name, r.OpKind); err == nil {
			s.mu.Lock()
			o.resumed = true
			o.resumedStep = r.OpStep
			s.mu.Unlock()
			if err := s.invalid(ctx, r); err != nil {
				// Its manifest is one this host cannot read: the
				// operation ends here, and the stack stays as it is.
				s.finish(r.Name, o, err)
				continue
			}
			s.finish(r.Name, o, s.resume(ctx, o, r))
		}
	}
	s.initBootJob(ctx, boot, newBoot, rows)
	// Reflect any autostart stacks whose interrupted op was just resumed above.
	for _, r := range rows {
		if r.OpKind == "" {
			continue
		}
		if _, terminal := s.bootJobItemTerminal(r.Name); terminal {
			continue
		}
		s.mu.Lock()
		o := s.ops[r.Name]
		var errMsg string
		var attemptID int64
		var done bool
		if o != nil && o.resumed {
			errMsg = o.err
			attemptID = o.attempt
			done = !o.finished.IsZero()
		}
		s.mu.Unlock()
		if done {
			if errMsg != "" {
				s.bootJobSetFailed(r.Name, resultFailed, errMsg, attemptID)
			} else {
				s.bootJobSetReady(r.Name, attemptID)
			}
		}
	}
	s.signalRecoveryReady()
	for _, r := range rows {
		if r.OpKind != "" || r.WantRunning == 0 {
			continue
		}
		if prevState, terminal := s.bootJobItemTerminal(r.Name); terminal {
			if prevState == jobs.ItemFailed {
				// Do not replay a failed boot item on a mid-boot daemon restart.
				continue
			}
		}
		loc := s.resolveState(ctx, r.Name)
		if err := s.invalid(ctx, r); err != nil {
			// Its manifest is one this host cannot read: it stays stopped,
			// and the list shows why.
			s.event(r.Name, journal.Warning, "not started with the host: %v", err)
			code, msg := stackErrorCode(err)
			s.bootJobSetFailed(r.Name, code, msg, 0)
			continue
		}
		switch loc.Status {
		case stateUnavailable:
			s.log.Warn("stack waiting for unmounted storage", "stack", r.Name, "array", loc.Array, "mountpoint", loc.MountPath)
			s.event(r.Name, journal.Warning, "waiting for %s (%s)", loc.Array, loc.MountPath)
			s.bootJobSetWaiting(r.Name, "storage_wait", fmt.Sprintf("Waiting for storage %s (%s).", loc.Array, loc.MountPath))
			continue
		case stateReadOnly:
			s.log.Warn("stack not started because storage is read-only", "stack", r.Name, "array", loc.Array, "mountpoint", loc.MountPath)
			s.event(r.Name, journal.Warning, "not started: %s (%s) is read-only", loc.Array, loc.MountPath)
			s.bootJobSetFailed(r.Name, "storage_read_only", fmt.Sprintf("Storage %s (%s) is read-only.", loc.Array, loc.MountPath), 0)
			continue
		case stateMissing:
			s.log.Warn("stack not started because its state folder is missing", "stack", r.Name)
			s.event(r.Name, journal.Warning, "not started: state folder is missing")
			s.bootJobSetFailed(r.Name, "storage_missing", "State directory is missing.", 0)
			continue
		}
		o, err := s.beginNow(r.Name, opStart)
		if err != nil {
			// The operator got to the stack first, with an update of a stack
			// not yet started. That update only builds; start the stack
			// once it is done, without holding up the stacks after it.
			s.event(r.Name, journal.Info, "not started with the host yet: %v; it starts when that is done", err)
			s.bootJobSetWaiting(r.Name, "stack_busy", fmt.Sprintf("Waiting for another operation on stack %s.", r.Name))
			go s.startOnceIdle(ctx, r.Name)
			continue
		}
		s.startWanted(ctx, o, r.Name)
	}
	s.bootJobMaybeFinish()
}

// startWanted starts a stack for StartWanted and tells the operator when it
// does not start.
func (s *Service) startWanted(ctx context.Context, o *operation, name string) {
	_, alreadyDone := s.bootJobItemTerminal(name)
	if !alreadyDone {
		s.bootJobSetStarting(name)
		s.bootJobAttachProgress(o, name)
	}
	err := s.start(ctx, o, name)
	s.finish(name, o, err)
	s.mu.Lock()
	attemptID := o.attempt
	s.mu.Unlock()
	if !alreadyDone && !s.daemonStopping() {
		if err == nil {
			s.bootJobSetReady(name, attemptID)
		} else if errors.Is(err, errStartCancelled) {
			s.bootJobSetSkipped(name)
		} else {
			code, msg := stackErrorCode(err)
			s.bootJobSetFailed(name, code, msg, attemptID)
		}
	}
	if err != nil && ctx.Err() == nil && !errors.Is(err, errStartCancelled) && !s.bootJobTracks(name) {
		s.notify(ctx, name, "stack.start", "Stack "+name+" did not start", err, notifications.CodeStackNotStarted)
	}
}

// startOnceIdle waits for the stack's operation to end, then starts the
// stack if it is still meant to run and that operation did not start it.
func (s *Service) startOnceIdle(ctx context.Context, name string) {
	if s.waitOp(ctx, name) != nil {
		return
	}
	r, err := s.row(ctx, name)
	if err != nil || r.WantRunning == 0 {
		s.bootJobSetSkipped(name)
		s.bootJobMaybeFinish()
		return
	}
	if s.isRunning(ctx, name) {
		s.bootJobSetReady(name, 0)
		s.bootJobMaybeFinish()
		return
	}
	o, err := s.begin(ctx, name, opStart)
	if err != nil {
		return
	}
	s.startWanted(ctx, o, name)
	s.bootJobMaybeFinish()
}

func (s *Service) notify(ctx context.Context, name, event, title string, cause error, code notifications.Code) {
	if s.notifier == nil {
		return
	}
	if _, err := s.notifier.Send(ctx, notifications.Message{
		Severity: notifications.Alert, Title: title, Body: cause.Error(), Path: "/stacks/" + name, Event: event, Key: "stack:" + name,
		Code: code, Fields: notifications.Fields{"stack": name, "error": cause.Error()},
	}); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
		s.log.Warn("stack notification not delivered", "stack", name, "error", err)
	}
}

// generation returns the stack's current generation, or nil when nothing is
// built.
func (s *Service) generation(ctx context.Context, r store.Stack) (*store.StackGeneration, error) {
	if r.Generation == 0 {
		return nil, nil
	}
	g, err := s.st.Queries().GetStackGeneration(ctx, store.GetStackGenerationParams{Stack: r.Name, ID: r.Generation})
	if err != nil {
		return nil, fmt.Errorf("stack %s: generation %d: %w", r.Name, r.Generation, err)
	}
	return &g, nil
}

// previous returns the generation a rollback goes to.
func (s *Service) previous(ctx context.Context, r store.Stack) (store.StackGeneration, error) {
	g, err := s.st.Queries().PreviousStackGeneration(ctx, store.PreviousStackGenerationParams{Stack: r.Name, ID: r.Generation})
	if errors.Is(err, sql.ErrNoRows) {
		return store.StackGeneration{}, httpx.Conflict("no_previous_generation",
			"stack %q has no earlier generation to go back to", r.Name)
	}
	return g, err
}

// buildApproved builds the approved commit into a new generation of the
// stack's profile and makes it the current one.
func (s *Service) buildApproved(ctx context.Context, o *operation, r store.Stack) (store.StackGeneration, error) {
	if r.ApprovedRev == "" {
		return store.StackGeneration{}, notApproved(r.Name)
	}
	m, err := s.approvedRead(r)
	if err != nil {
		return store.StackGeneration{}, err
	}
	ctx = s.logCommandsTo(ctx, o)
	// Until the profile names the build, only this keeps a collection of
	// the store's garbage away from it.
	defer s.gate.Hold()()
	nixpkgsRev, err := s.nixpkgsFor(ctx, r, m)
	if err != nil {
		s.setResult(o, resultBuildFailed)
		return store.StackGeneration{}, err
	}
	s.at(o, StackStepBuild)
	ctx = s.trackNix(ctx, o)
	s.phase(o, "building %s with nixpkgs %s", short(r.ApprovedRev), short(nixpkgsRev))
	system, hostIDs, err := s.buildWrapped(ctx, o, r, m, nixpkgsRev)
	if err != nil {
		s.setResult(o, resultBuildFailed)
		return store.StackGeneration{}, err
	}
	s.mu.Lock()
	beforeCommit := o.beforeCommit
	s.mu.Unlock()
	if beforeCommit != nil {
		if err := beforeCommit(ctx); err != nil {
			return store.StackGeneration{}, err
		}
	}
	id, err := s.setProfile(ctx, r.Name, system)
	if err != nil {
		return store.StackGeneration{}, err
	}
	g := store.StackGeneration{
		Stack: r.Name, ID: id, Rev: r.ApprovedRev, Url: r.ApprovedUrl,
		Manifest: r.ApprovedManifest, MinVersion: r.ApprovedMinVersion, System: system, BuiltAt: s.now().UnixMilli(), NixpkgsRev: nixpkgsRev,
		HostIds: hostIDs,
	}
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		if err := q.UpsertStackGeneration(ctx, store.UpsertStackGenerationParams{
			Stack: g.Stack, ID: g.ID, Rev: g.Rev, Url: g.Url, Manifest: g.Manifest, MinVersion: g.MinVersion, System: g.System, Now: g.BuiltAt,
			NixpkgsRev: g.NixpkgsRev, HostIds: g.HostIds,
		}); err != nil {
			return err
		}
		if err := q.SetStackHostIDs(ctx, store.SetStackHostIDsParams{Name: r.Name, HostIds: g.HostIds}); err != nil {
			return err
		}
		// What waited is built; the next check starts the count again.
		if err := q.SetStackDependenciesSince(ctx, store.SetStackDependenciesSinceParams{Name: r.Name, Since: 0}); err != nil {
			return err
		}
		if err := q.SetStackGeneration(ctx, store.SetStackGenerationParams{Name: r.Name, Generation: id}); err != nil {
			return err
		}
		// From here the new generation is the current one, and an
		// interrupted operation has something to verify or undo.
		return q.SetStackOpStep(ctx, store.SetStackOpStepParams{Name: r.Name, Step: stepActivating})
	})
	if err == nil {
		s.recordOwnNixpkgs(ctx, g, r.SshKey)
		s.builtAppVersions(ctx, r, g, m.appPackages())
	}
	return g, err
}

// ensureSubnet returns the stack's subnet, allocating one on first use.
func (s *Service) ensureSubnet(ctx context.Context, name string) (string, error) {
	var subnet string
	err := s.st.Tx(ctx, func(q *store.Queries) error {
		rows, err := q.ListStacks(ctx)
		if err != nil {
			return err
		}
		used := make([]string, 0, len(rows))
		for _, r := range rows {
			if r.Name == name && r.Subnet != "" {
				subnet = r.Subnet
				return nil
			}
			used = append(used, r.Subnet)
		}
		if subnet, err = allocSubnet(used); err != nil {
			return err
		}
		return q.SetStackSubnet(ctx, store.SetStackSubnetParams{Name: name, Subnet: subnet})
	})
	return subnet, err
}

// connect puts the host half of a running stack in place: firewall, veth
// address, routes. Every step replaces what is there, so it is also how a
// changed manifest takes effect.
func (s *Service) connect(ctx context.Context, r store.Stack, subnet string, ev enabledView) error {
	if err := s.applyRules(ctx, r, subnet, ev); err != nil {
		return err
	}
	if err := s.linkUp(ctx, r.Name, subnet); err != nil {
		return err
	}
	if err := s.startStackRoutes(ctx, r.Name, stackAddr(subnet)); err != nil {
		return err
	}
	s.refreshLinkedPeers(ctx, r.Name)
	return nil
}

func (s *Service) start(ctx context.Context, o *operation, name string) error {
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	if _, err := s.stateDirWrite(ctx, name); err != nil {
		return err
	}
	g, err := s.generation(ctx, r)
	if err != nil {
		return err
	}
	installed := g == nil
	if installed {
		s.plan(o, StackStepFetch, StackStepBuild, StackStepStart, StackStepHealth)
	} else {
		s.plan(o, StackStepStart, StackStepHealth)
	}
	if g == nil {
		// An install. A plain start of something already built is not
		// stored: nothing about it needs finishing or undoing.
		if err := s.recordOp(ctx, name, opStart, nil); err != nil {
			return err
		}
		defer s.clearOp(ctx, name)
		if o.attempt == 0 {
			s.startAttempt(ctx, o, name, attemptInstall, r.ApprovedRev, 0)
		}
		built, err := s.buildApproved(ctx, o, r)
		if err != nil {
			return err
		}
		s.attemptBuilt(ctx, o, built.ID, "", built.System)
		g = &built
	}
	m, err := s.genManifest(g)
	if err != nil {
		return err
	}
	cur, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	cur, err = s.reconcileForStart(ctx, cur, g, m, o)
	if err != nil {
		return err
	}
	ev := viewEnabledRow(cur, m)
	// Every start path (boot, thaw, retry) meets this before the health wait.
	if err := s.misfitGate(name, m); err != nil {
		return err
	}
	subnet, err := s.ensureSubnet(ctx, name)
	if err != nil {
		return err
	}
	if !s.isRunning(ctx, name) {
		if err := s.profileGate(name, g.ID); err != nil {
			return err
		}
		s.at(o, StackStepStart)
		s.phase(o, "starting the container")
		if err := s.prepare(ctx, name, subnet); err != nil {
			return err
		}
		// The rules go in before the container exists, so its interface
		// never carries traffic without them; boot gives it its address.
		if err := s.applyRules(ctx, cur, subnet, ev); err != nil {
			return err
		}
		if err := s.boot(ctx, name, subnet, ev); err != nil {
			return err
		}
	}
	if err := s.connect(ctx, cur, subnet, ev); err != nil {
		return err
	}
	if err := s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: name, Want: 1}); err != nil {
		return err
	}
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	s.mu.Lock()
	o.cancelWait = wcancel
	s.mu.Unlock()
	s.at(o, StackStepHealth)
	s.phase(o, "waiting for it to be healthy")
	err = s.waitHealthy(wctx, name, stackAddr(subnet), ev)
	s.mu.Lock()
	o.cancelWait = nil
	s.mu.Unlock()
	if err != nil {
		if wctx.Err() != nil && ctx.Err() == nil {
			return errStartCancelled
		}
		return fmt.Errorf("the stack is started but not healthy: %w", err)
	}
	s.phase(o, "running generation %d (%s)", g.ID, short(g.Rev))
	if installed {
		s.backupFoldersAdded(ctx, name, nil, *g)
	}
	return nil
}

func (s *Service) stop(ctx context.Context, o *operation, name string) error {
	if err := s.st.Queries().SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: name, Want: 0}); err != nil {
		return err
	}
	s.phase(o, "stopping the container")
	// The routes go even when the container does not stop. The firewall
	// stays until it has: the host trusts the stack's interface, so a
	// container that outlives its rules could reach everything.
	err := errors.Join(s.stopStackRoutes(ctx, name), s.halt(ctx, name))
	if !s.isStopped(ctx, name) {
		return errors.Join(err, errors.New("the container is still running; its firewall rules are left in place"))
	}
	if err = errors.Join(err, s.removeRules(ctx, name)); err == nil {
		s.phase(o, "stopped")
	}
	return err
}

// activate moves a running stack from the manifest it was booted under to
// generation g, which the profile already points at. The system is switched
// in place; the container is restarted instead when its arguments changed
// (binds only a new container gets), or when the switch fails. The arguments
// are compared with the ones the container was booted with, so a path value
// changed since is applied too; a container booted before they were recorded
// is compared with what from gives.
func (s *Service) activate(ctx context.Context, o *operation, r store.Stack, from Manifest, g store.StackGeneration) error {
	m, err := s.genManifest(&g)
	if err != nil {
		return err
	}
	name := r.Name
	// The record is read again: an earlier activation in this operation
	// (the one a rollback undoes) may have booted the container since r.
	cur, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	prevRow := cur
	prevEV := viewEnabledRow(prevRow, from)
	cur, err = s.reconcileForStart(ctx, cur, &g, m, o)
	if err != nil {
		return err
	}
	ev := viewEnabledRow(cur, m)
	booted := bootedArgs(cur)
	if booted == nil {
		if booted, err = s.bootArgs(name, prevEV); err != nil {
			return err
		}
	}
	next, err := s.bootArgs(name, ev)
	if err != nil {
		return fmt.Errorf("binding the stack's paths: %w", err)
	}
	// A switch in place boots nothing that would render /run/secrets: render
	// it for the generation activated, before its services start.
	if err := s.renderVars(ctx, name, m); err != nil {
		return fmt.Errorf("delivering the stack's variables: %w", err)
	}
	// A forced update restarts what it activates; going back from it does not
	// have to.
	restart := !sameBoot(booted, next) || (o.forced && !o.undoing)
	s.at(o, StackStepSwitch)
	if !restart {
		s.phase(o, "switching to generation %d", g.ID)
		// Sync disabled-service masks before switching in place so a unit a
		// disabled service gained (or a newly added disabled service) is
		// masked before switch-to-configuration starts units.
		oldMasks := prevEV.masks
		newMasks := ev.masks
		added, removed := diffMasks(oldMasks, newMasks)
		if err := s.writeMasks(name, newMasks); err != nil {
			return fmt.Errorf("writing the stack's disabled services: %w", err)
		}
		if len(added) > 0 || len(removed) > 0 {
			if err := s.syncLiveMasks(ctx, cur, added, removed); err != nil {
				s.log.Warn("syncing disabled services before switch failed; restarting the container instead", "stack", name, "generation", g.ID, "error", err)
				restart = true
			}
		}
		if !restart {
			// A switch that fails leaves the system between two generations.
			// Booting the target generation is the defined state to judge.
			if err := s.switchSystem(ctx, name); err != nil {
				s.log.Warn("switching in place failed; restarting the container instead", "stack", name, "generation", g.ID, "error", err)
				restart = true
			} else if len(added) > 0 {
				// Stop any unit that was running before it became masked.
				if err := s.stopUnits(ctx, name, added); err != nil {
					s.log.Warn("stopping newly disabled units after switch failed", "stack", name, "units", added, "error", err)
				}
			}
		}
	}
	if restart {
		s.phase(o, "restarting the container on generation %d", g.ID)
		if err := s.halt(ctx, name); err != nil {
			return err
		}
		// The link gets its address during the boot, so the new
		// generation's rules go in first.
		if err := s.applyRules(ctx, cur, r.Subnet, ev); err != nil {
			return err
		}
		if err := s.boot(ctx, name, r.Subnet, ev); err != nil {
			return err
		}
	}
	if err := s.connect(ctx, cur, r.Subnet, ev); err != nil {
		return err
	}
	s.at(o, StackStepHealth)
	s.phase(o, "waiting for generation %d to be healthy", g.ID)
	return s.waitHealthy(ctx, name, stackAddr(r.Subnet), ev)
}

func (s *Service) update(ctx context.Context, o *operation, name string) error {
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	prev, err := s.generation(ctx, r)
	if err != nil {
		return err
	}
	// A stack that is not running is only built: nothing is switched to.
	if prev == nil || !s.isRunning(ctx, name) {
		s.plan(o, StackStepFetch, StackStepBuild)
	} else {
		s.plan(o, StackStepFetch, StackStepBuild, StackStepSwitch, StackStepHealth)
	}
	if err := s.recordOp(ctx, name, opUpdate, prev); err != nil {
		return err
	}
	var fromGen int64
	var fromSystem string
	if prev != nil {
		fromGen, fromSystem = prev.ID, prev.System
	}
	s.startAttempt(ctx, o, name, attemptUpdate, r.ApprovedRev, fromGen)
	g, err := s.buildApproved(ctx, o, r)
	if err != nil {
		s.clearOp(ctx, name)
		return err
	}
	s.attemptBuilt(ctx, o, g.ID, fromSystem, g.System)
	if prev == nil || !s.isRunning(ctx, name) {
		if m, merr := s.genManifest(&g); merr == nil {
			if cur, rerr := s.row(ctx, name); rerr == nil {
				if cur, err = s.reconcileForStart(ctx, cur, &g, m, o); err != nil {
					s.clearOp(ctx, name)
					return err
				}
				_ = s.writeMasks(name, viewEnabledRow(cur, m).masks)
			}
		}
		s.clearOp(ctx, name)
		// It may have stopped while it was built.
		s.replan(o, StackStepFetch, StackStepBuild)
		s.phase(o, "built generation %d (%s); the stack is not running", g.ID, short(g.Rev))
		return nil
	}
	from, err := s.genManifest(prev)
	if err != nil {
		return err
	}
	return s.settle(ctx, o, r, g, prev, s.activate(ctx, o, r, from, g))
}

// settle ends an install or update whose activation of g returned cause: a
// healthy generation stays, an unhealthy one is rolled back to prev. A
// daemon that is shutting down does neither; the stored operation makes the
// next daemon finish it. A forced update can activate what already ran: then
// there is nothing to go back to, and the stack is left as it is.
func (s *Service) settle(ctx context.Context, o *operation, r store.Stack, g store.StackGeneration, prev *store.StackGeneration, cause error) error {
	if cause == nil {
		s.clearOp(ctx, r.Name)
		s.phase(o, "running generation %d (%s)", g.ID, short(g.Rev))
		s.backupFoldersAdded(ctx, r.Name, prev, g)
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted while activating generation %d (%s): %w", g.ID, short(g.Rev), ctx.Err())
	}
	if prev == nil {
		s.clearOp(ctx, r.Name)
		return cause
	}
	if sameBuild(g, *prev) {
		s.clearOp(ctx, r.Name)
		return fmt.Errorf("generation %d (%s) failed (%w); it is the one that ran before, so there is nothing to roll back to", g.ID, short(g.Rev), cause)
	}
	err := s.revert(ctx, o, r, g, *prev, cause)
	s.clearOp(ctx, r.Name)
	return err
}

// sameBuild reports whether g is prev, built again with nothing changed.
func sameBuild(g, prev store.StackGeneration) bool {
	return g.ID == prev.ID && g.Rev == prev.Rev && g.Manifest == prev.Manifest && g.System == prev.System &&
		g.NixpkgsRev == prev.NixpkgsRev && g.HostIds == prev.HostIds
}

// revert takes a running stack from the unhealthy generation g back to
// prev, the generation that ran before. g is marked failed and is never a
// rollback target again. The returned error says what happened; it is never
// nil.
func (s *Service) revert(ctx context.Context, o *operation, r store.Stack, g, prev store.StackGeneration, cause error) error {
	name := r.Name
	s.log.Warn("stack update is unhealthy; rolling back", "stack", name, "generation", g.ID, "error", cause)
	s.mu.Lock()
	o.undoing = true
	s.mu.Unlock()
	ctx = s.logCommandsTo(ctx, o)
	back := func() error {
		failed, err := s.genManifest(&g)
		if err != nil {
			return err
		}
		// A commit that builds the same system (only the manifest changed)
		// reuses the generation, so there is no other generation to go to:
		// the row gets the commit and manifest that ran before.
		if g.ID == prev.ID {
			if err := s.st.Queries().UpsertStackGeneration(ctx, store.UpsertStackGenerationParams{
				Stack: name, ID: prev.ID, Rev: prev.Rev, Url: prev.Url, Manifest: prev.Manifest, MinVersion: prev.MinVersion, System: prev.System, Now: prev.BuiltAt,
				NixpkgsRev: prev.NixpkgsRev, HostIds: prev.HostIds,
			}); err != nil {
				return err
			}
			return s.activate(ctx, o, r, failed, prev)
		}
		if err := s.st.Queries().MarkStackGenerationFailed(ctx, store.MarkStackGenerationFailedParams{Stack: name, ID: g.ID}); err != nil {
			return err
		}
		if err := s.switchProfile(ctx, name, prev.ID); err != nil {
			return err
		}
		if err := s.st.Queries().SetStackGeneration(ctx, store.SetStackGenerationParams{Name: name, Generation: prev.ID}); err != nil {
			return err
		}
		return s.activate(ctx, o, r, failed, prev)
	}
	if err := back(); err != nil {
		err = fmt.Errorf("generation %d (%s) was not healthy (%w), and going back to generation %d failed: %w",
			g.ID, short(g.Rev), cause, prev.ID, err)
		s.notify(ctx, name, "stack.update", "Stack "+name+": update failed and so did the rollback", err, notifications.CodeStackRollbackFailed)
		return err
	}
	s.setResult(o, resultRolledBack)
	err := fmt.Errorf("generation %d (%s) was not healthy (%w); rolled back to generation %d (%s)",
		g.ID, short(g.Rev), cause, prev.ID, short(prev.Rev))
	if g.ID == prev.ID {
		err = fmt.Errorf("commit %s was not healthy (%w); generation %d is back on commit %s", short(g.Rev), cause, prev.ID, short(prev.Rev))
	}
	s.notify(ctx, name, "stack.update", "Stack "+name+": update rolled back", err, notifications.CodeStackUpdateRolledBack)
	return err
}

// Steps of a stored operation.
const (
	stepBuilding   = "building"
	stepActivating = "activating"
)

// recordOp stores an install or update before it changes anything, with the
// generation to go back to.
func (s *Service) recordOp(ctx context.Context, name, kind string, prev *store.StackGeneration) error {
	p := ""
	if prev != nil {
		b, err := json.Marshal(prev)
		if err != nil {
			return err
		}
		p = string(b)
	}
	return s.st.Queries().SetStackOp(ctx, store.SetStackOpParams{
		Name: name, Kind: kind, Step: stepBuilding, Prev: p, Now: s.now().UnixMilli(),
	})
}

// clearOp forgets the stored operation once it has ended. While the daemon
// is shutting down it stays, so the next daemon finishes it.
func (s *Service) clearOp(ctx context.Context, name string) {
	s.mu.Lock()
	bg := s.ctx
	s.mu.Unlock()
	if bg != nil && bg.Err() != nil {
		return
	}
	if err := s.st.Queries().ClearStackOp(context.WithoutCancel(ctx), name); err != nil {
		s.log.Warn("could not clear the stored stack operation", "stack", name, "error", err)
	}
}

// resume finishes the install or update a daemon restart interrupted. One
// that was still building is abandoned with nothing changed. One that had
// switched generations is activated again and health-checked, and rolled
// back like any update when it is not healthy.
func (s *Service) resume(ctx context.Context, o *operation, r store.Stack) error {
	name := r.Name
	var prev *store.StackGeneration
	if r.OpPrev != "" {
		prev = &store.StackGeneration{}
		if err := json.Unmarshal([]byte(r.OpPrev), prev); err != nil {
			return fmt.Errorf("stored operation: %w", err)
		}
	}
	s.log.Info("finishing an interrupted stack operation", "stack", name, "operation", r.OpKind, "step", r.OpStep)
	if r.OpStep != stepActivating {
		// The profile may already point at the new build; the database does not.
		if prev != nil {
			if err := s.switchProfile(ctx, name, prev.ID); err != nil {
				return err
			}
		}
		s.clearOp(ctx, name)
		if r.OpKind == opStart || r.WantRunning != 0 {
			return s.start(ctx, o, name)
		}
		s.phase(o, "the interrupted %s was abandoned before anything changed", r.OpKind)
		return nil
	}
	cur, err := s.generation(ctx, r)
	if err != nil {
		return err
	}
	running := s.isRunning(ctx, name)
	if cur == nil || (!running && r.WantRunning == 0 && r.OpKind != opStart) {
		s.clearOp(ctx, name)
		s.phase(o, "the interrupted %s had nothing left to do", r.OpKind)
		return nil
	}
	var cause error
	if running && prev != nil {
		from, err := s.genManifest(prev)
		if err != nil {
			return err
		}
		cause = s.activate(ctx, o, r, from, *cur)
	} else {
		cause = s.start(ctx, o, name)
	}
	err = s.settle(ctx, o, r, *cur, prev, cause)
	if err != nil && prev == nil && ctx.Err() == nil {
		s.notify(ctx, name, "stack.start", "Stack "+name+" did not start", err, notifications.CodeStackNotStarted)
	}
	return err
}

func (s *Service) rollback(ctx context.Context, o *operation, name string, to int64) error {
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	cur, err := s.generation(ctx, r)
	if err != nil {
		return err
	}
	prev, err := s.target(ctx, r, to)
	if err != nil {
		return err
	}
	if s.isRunning(ctx, name) {
		s.plan(o, StackStepSwitch, StackStepHealth)
	} else {
		s.plan(o, StackStepSwitch)
	}
	s.startAttempt(ctx, o, name, attemptRollback, prev.Rev, r.Generation)
	curSystem := ""
	if cur != nil {
		curSystem = cur.System
	}
	s.attemptBuilt(ctx, o, prev.ID, curSystem, prev.System)
	ctx = s.logCommandsTo(ctx, o)
	if err := s.switchProfile(ctx, name, prev.ID); err != nil {
		return err
	}
	if err := s.st.Queries().SetStackGeneration(ctx, store.SetStackGenerationParams{Name: name, Generation: prev.ID}); err != nil {
		return err
	}
	if !s.isRunning(ctx, name) {
		s.phase(o, "back on generation %d (%s); the stack is not running", prev.ID, short(prev.Rev))
		return nil
	}
	from, err := s.genManifest(cur)
	if err != nil {
		return err
	}
	if err := s.activate(ctx, o, r, from, prev); err != nil {
		return fmt.Errorf("generation %d is not healthy: %w", prev.ID, err)
	}
	s.phase(o, "running generation %d (%s)", prev.ID, short(prev.Rev))
	return nil
}

// forget removes what the runtime keeps for a stack outside the database:
// its routes, its rules, its disabled services' links and its profile,
// which leaves its generations to the next collection of the store
// (nixstore.go). The state directory stays: it holds the stack's data.
func (s *Service) forget(ctx context.Context, name string) error {
	return errors.Join(s.stopStackRoutes(ctx, name), s.removeRules(ctx, name), s.removeMasks(name), os.RemoveAll(s.profileDir(name)))
}

func short(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

// Monitor watches the stacks the operator left running until ctx ends. A
// stack whose container is gone is started again. A stack whose health
// check fails unhealthyAfter times in a row is reported as a problem, which
// closes when the check passes again, or when the stack is no longer checked
// (stopped, unapproved, invalid, frozen or removed). Stacks with an operation
// running are left to that operation.
func (s *Service) Monitor(ctx context.Context) {
	fails := map[string]int{}
	t := time.NewTicker(s.monitorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.monitorOnce(ctx, fails)
		}
	}
}

// unhealthyAfter is how many failed checks in a row make a stack a problem:
// one failed probe is a restart inside the stack more often than an outage.
const unhealthyAfter = 3

func (s *Service) monitorOnce(ctx context.Context, fails map[string]int) {
	// Starting and stopping change want_running; the lock follows here, and
	// pending stack updates send info notices once per state.
	s.writeLock(ctx)
	s.CheckStateProblems(ctx)
	if s.checkMu.TryLock() {
		s.notifyUpdates(ctx)
		s.checkMu.Unlock()
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		s.log.Warn("stack monitor cannot list stacks", "error", err)
		return
	}
	checked := make(map[string]bool, len(rows))
	defer func() { s.settleProblems(ctx, checked) }()
	for _, r := range rows {
		name, key := r.Name, problemKey(r.Name)
		if r.WantRunning == 0 {
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		// A stack with no approved commit cannot start: trying again
		// every pass only fails again until the operator approves it.
		if r.ApprovedRev == "" {
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		// An invalid stack is not started; the list shows why.
		if s.invalid(ctx, r) != nil {
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		// A stack whose state is waiting on an unmounted array, read-only,
		// or missing is handled by storage/state problems, not restarted here.
		if loc := s.resolveState(ctx, name); loc.Status != stateOK {
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		// A frozen stack answers nothing until it is thawed; that is the
		// operator's choice, not a fault.
		if s.frozen(ctx, name) {
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		checked[name] = true
		// The check holds the stack's operation slot so no start, stop or
		// update runs under it. A plain health check then gives the slot
		// back with the operator's last operation in it; a start of a dead
		// stack is an operation of its own and stays.
		o, giveBack, err := s.beginCheck(name)
		if err != nil {
			continue // an operation is running; it reports its own outcome
		}
		// rows is as old as the pass, and a start earlier in it can take
		// minutes. A stop or removal that finished since then holds for
		// as long as the stack's slot is held, so the row is read again.
		if r, err = s.row(ctx, name); err != nil || r.WantRunning == 0 {
			giveBack()
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		if !s.isRunning(ctx, name) {
			s.log.Warn("stack is not running; starting it", "stack", name)
			s.mu.Lock()
			o.check = false
			s.mu.Unlock()
			err = s.start(ctx, o, name)
			s.finish(name, o, err)
		} else {
			err = s.probeStack(ctx, r)
			giveBack()
		}
		if errors.Is(err, errStartCancelled) {
			delete(fails, name)
			s.clearUnhealthyErr(name)
			continue
		}
		if ctx.Err() != nil || s.notifier == nil {
			continue
		}
		if err == nil {
			if fails[name] >= unhealthyAfter {
				s.log.Info("stack is healthy again", "stack", name)
			}
			delete(fails, name)
			s.clearUnhealthyErr(name)
			if _, err := s.notifier.Resolve(ctx, key); err != nil {
				s.log.Warn("stack problem not resolved", "stack", name, "error", err)
			}
			continue
		}
		fails[name]++
		if fails[name] < unhealthyAfter {
			continue
		}
		errText := err.Error()
		if fails[name] == unhealthyAfter || s.lastUnhealthyErr(name) != errText {
			s.log.Warn("stack is unhealthy", "stack", name, "error", err)
			s.setUnhealthyErr(name, errText)
		}
		if _, rerr := s.notifier.Report(ctx, notifications.Problem{
			Key: key, Title: "Stack " + title(r) + " is unhealthy", Detail: err.Error(), Path: "/stacks/" + name, Event: "stack.unhealthy",
			Code: notifications.CodeStackUnhealthy, Fields: notifications.Fields{"stack": name, "label": r.Label, "error": err.Error()},
		}); rerr != nil {
			s.log.Warn("stack problem not reported", "stack", name, "error", rerr)
		}
	}
}

func (s *Service) lastUnhealthyErr(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unhealthyErr[name]
}

func (s *Service) setUnhealthyErr(name, errText string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unhealthyErr == nil {
		s.unhealthyErr = map[string]string{}
	}
	s.unhealthyErr[name] = errText
}

func (s *Service) clearUnhealthyErr(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.unhealthyErr, name)
}

// settleProblems resolves the open "unhealthy" problems of stacks the
// monitor did not check: no check would ever close them, and an open problem
// reminds daily. Problems of checked stacks are the checks' to resolve.
func (s *Service) settleProblems(ctx context.Context, checked map[string]bool) {
	if s.notifier == nil || ctx.Err() != nil {
		return
	}
	open, err := s.notifier.OpenProblems(ctx)
	if err != nil {
		s.log.Warn("stack monitor cannot read open problems", "error", err)
		return
	}
	for _, p := range open {
		name, ok := strings.CutPrefix(p.Key, problemKey(""))
		if !ok || checked[name] {
			continue
		}
		if _, err := s.notifier.Resolve(ctx, p.Key); err != nil {
			s.log.Warn("stack problem not resolved", "stack", name, "error", err)
		}
	}
}

// probeStack runs the health check of the stack's current generation once.
func (s *Service) probeStack(ctx context.Context, r store.Stack) error {
	g, err := s.generation(ctx, r)
	if err != nil || g == nil {
		return err
	}
	m, err := s.genManifest(g)
	if err != nil {
		return err
	}
	return s.checkHealth(ctx, r.Name, stackAddr(r.Subnet), viewEnabledRow(r, m))
}

// trackNix records which commands iets hands to Nix during this build.
// An empty list means the operation builds a stack but has no fallbacks.
func (s *Service) trackNix(ctx context.Context, o *operation) context.Context {
	s.mu.Lock()
	o.nixFallbacks = []string{}
	s.mu.Unlock()
	return iets.WithFallback(ctx, func(command string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !slices.Contains(o.nixFallbacks, command) {
			o.nixFallbacks = append(o.nixFallbacks, command)
		}
	})
}
