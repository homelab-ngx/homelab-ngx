// Command homelab-backup-runner copies one backup run's folders to its
// destinations with rclone and restic, and records how far it came.
//
// It is a one-way pipeline: a tool's output is read line by line, each line
// becomes an event, and one goroutine applies the events to the run's state
// and rewrites the state file. Nothing flows back. The daemon starts it in a
// sandboxed transient unit and reads the state file; the runner never talks to
// the daemon or its database.
//
// It uses the standard library only (see TestStandardLibraryOnly).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

// Exit codes: 0 only when every item succeeded.
const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

// Set at build time (-X) to the tools this build ships with; RCLONE_BIN and
// RESTIC_BIN override them, and PATH is the fallback.
var (
	rcloneBin = ""
	resticBin = ""
)

func main() { os.Exit(realMain(os.Args[1:], os.Stderr)) }

func realMain(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("homelab-backup-runner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	specPath := fs.String("spec", "", "path of the run's spec file (deleted once read)")
	statePath := fs.String("state", "", "path of the state file to write")
	modeFlag := fs.String("mode", runfile.ModeBackup, "run mode (must agree with spec.mode)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *specPath == "" || *statePath == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: homelab-backup-runner --spec <path> --state <path> [--mode <mode>]")
		return exitUsage
	}
	spec, err := runfile.ReadSpec(*specPath)
	// The spec holds secrets: it goes whether or not it could be read.
	if rmErr := os.Remove(*specPath); rmErr != nil && !os.IsNotExist(rmErr) {
		fmt.Fprintf(stderr, "remove spec: %v\n", rmErr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "read spec: %v\n", err)
		return exitUsage
	}

	// Both the spec and --mode must agree. A runner older than a mode fails
	// on the unknown mode value and never copies its spec.
	if err := spec.ValidateMode(*modeFlag); err != nil {
		fmt.Fprintln(stderr, err)
		return exitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	mode := spec.EffectiveMode()
	switch mode {
	case runfile.ModeProbe, runfile.ModeBrowse, runfile.ModeRestoreMeta, runfile.ModeRestorePlan:
		return runSingleShot(ctx, spec, *statePath, stderr)
	case runfile.ModeCheckOnly, runfile.ModeCheckRepo, runfile.ModeRestoreStacks:
		spec.Folders = nil
		spec.Stacks = nil
		spec.Server = nil
	}

	st, plans := initialState(spec, time.Now())
	r := &runner{spec: spec, plans: plans, log: &lineLog{w: stderr}, now: time.Now}
	r.track = newTracker(*statePath, st, r.log)
	result := r.run(ctx)
	if result == runfile.ResultSuccess {
		return exitOK
	}
	return exitFailed
}

// runSingleShot executes one single-destination restic RPC mode (probe, browse,
// restore-meta, restore-plan), catching panics and writing the final State file
// atomically.
func runSingleShot(ctx context.Context, spec *runfile.Spec, statePath string, stderr io.Writer) int {
	log := &lineLog{w: stderr}
	started := time.Now().UTC()
	st := &runfile.State{
		Version:   runfile.Version,
		RunID:     spec.RunID,
		StartedAt: started,
		UpdatedAt: started,
		Items:     []runfile.Item{},
	}
	mode := spec.EffectiveMode()
	setFailure := func(status, msg string) {
		switch mode {
		case runfile.ModeProbe:
			st.Probe = &runfile.ProbeResult{Status: status, Error: msg}
		case runfile.ModeBrowse:
			st.Browse = &runfile.BrowseResult{Status: status, Error: msg}
		case runfile.ModeRestoreMeta:
			st.Restore = &runfile.RestoreResult{Status: status, Error: msg}
		case runfile.ModeRestorePlan:
			st.RestorePlan = &runfile.RestorePlanResult{
				Status: status,
				Stacks: []runfile.RestorePlanStack{},
				Error:  msg,
			}
		}
	}

	var status, errMsg string
	func() {
		defer func() {
			if p := recover(); p != nil {
				log.printf("panic in %s: %v\n%s", mode, p, debug.Stack())
				status = runfile.StatusError
				errMsg = fmt.Sprintf("runner panic: %v", p)
				setFailure(status, errMsg)
			}
		}()
		if len(spec.Destinations) != 1 || spec.Destinations[0].Kind != runfile.KindRestic {
			status = runfile.StatusUnreachable
			errMsg = mode + " requires one restic destination"
			setFailure(status, errMsg)
			return
		}
		r := &runner{spec: spec, log: log, now: time.Now}
		rt := &resticTool{r: r, dest: spec.Destinations[0]}
		defer rt.cleanup()

		switch mode {
		case runfile.ModeProbe:
			res := rt.probe(ctx, *spec.Probe)
			st.Probe = &res
			status, errMsg = res.Status, res.Error
		case runfile.ModeBrowse:
			res := rt.browse(ctx, *spec.Browse)
			st.Browse = &res
			status, errMsg = res.Status, res.Error
		case runfile.ModeRestoreMeta:
			res := rt.restoreMeta(ctx, *spec.Restore)
			st.Restore = &res
			status, errMsg = res.Status, res.Error
		case runfile.ModeRestorePlan:
			res := rt.restorePlan(ctx, *spec.RestorePlan)
			st.RestorePlan = &res
			status, errMsg = res.Status, res.Error
		}
	}()

	now := time.Now().UTC()
	st.UpdatedAt = now
	st.FinishedAt = &now
	switch status {
	case runfile.StatusOK:
		st.Result = runfile.ResultSuccess
	case runfile.StatusCancelled:
		st.Result = runfile.ResultCancelled
		st.Error = errMsg
	default:
		st.Result = runfile.ResultFailure
		st.Error = errMsg
	}
	if err := runfile.WriteState(statePath, st); err != nil {
		log.printf("write %s state: %v", mode, err)
		return exitFailed
	}
	if status == runfile.StatusOK {
		return exitOK
	}
	return exitFailed
}

// lineLog writes whole lines to the journal from any goroutine.
type lineLog struct {
	mu sync.Mutex
	w  io.Writer
}

// maxLogLine bounds one journal line; a tool can print megabytes on one.
const maxLogLine = 4 << 10

func (l *lineLog) printf(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	if len(s) > maxLogLine {
		s = s[:maxLogLine] + " …(truncated)"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintln(l.w, s)
}

type runner struct {
	spec  *runfile.Spec
	plans []destPlan
	log   *lineLog
	track *tracker
	now   func() time.Time
}

type taskKind int

const (
	taskFolder taskKind = iota
	taskStack
	taskServer
	taskSkip
	taskRestoreFolder
)

type destTask struct {
	itemIdx       int
	kind          taskKind
	folder        runfile.Folder
	stack         runfile.Stack
	server        runfile.Server
	restoreFolder runfile.RestoreStackFolderSpec
	skipNote      string
}

type destPlan struct {
	destIdx int
	tasks   []destTask
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// initialState lists every item as pending, a destination followed by its
// tasks, so a reader sees the whole plan from the first write.
func initialState(spec *runfile.Spec, now time.Time) (*runfile.State, []destPlan) {
	mode := spec.EffectiveMode()
	st := &runfile.State{Version: runfile.Version, RunID: spec.RunID, Preview: mode == runfile.ModePreview, StartedAt: now, UpdatedAt: now, Items: []runfile.Item{}}
	plans := make([]destPlan, len(spec.Destinations))
	for di, d := range spec.Destinations {
		p := destPlan{destIdx: len(st.Items)}
		st.Items = append(st.Items, runfile.Item{
			Kind: runfile.ItemDestination, DestinationID: d.ID, Destination: d.Name, Result: runfile.ResultPending,
		})
		addTask := func(t destTask, label, path, note string) {
			t.itemIdx = len(st.Items)
			st.Items = append(st.Items, runfile.Item{
				Kind: runfile.ItemFolder, DestinationID: d.ID, Destination: d.Name,
				Label: label, Path: path, Note: note, Result: runfile.ResultPending,
			})
			p.tasks = append(p.tasks, t)
		}
		if mode == runfile.ModeRestoreStacks {
			for _, rf := range spec.RestoreStacks.Folders {
				label := firstNonEmpty(rf.Label, rf.Key)
				addTask(destTask{kind: taskRestoreFolder, restoreFolder: rf}, label, rf.TargetPath, "")
			}
		} else if mode != runfile.ModeCheckOnly {
			if d.Kind == runfile.KindRestic {
				for _, sk := range spec.Stacks {
					label := firstNonEmpty(sk.Label, sk.Name)
					addTask(destTask{kind: taskStack, stack: sk}, label, "", sk.Note)
				}
				for _, f := range spec.Folders {
					addTask(destTask{kind: taskFolder, folder: f}, f.Label, f.Path, f.Note)
				}
				if spec.Server != nil {
					srv := *spec.Server
					label := firstNonEmpty(srv.Label, "Server")
					addTask(destTask{kind: taskServer, server: srv}, label, "", srv.Note)
				}
			} else {
				// Mirrors (s3 via rclone) receive stack data folders and custom
				// paths only — never stack.json or server.json.
				for _, sk := range spec.Stacks {
					if len(sk.Folders) == 0 {
						label := firstNonEmpty(sk.Label, sk.Name)
						if sk.Fail != "" {
							f := runfile.Folder{Label: label, Fail: sk.Fail, Note: sk.Note}
							addTask(destTask{kind: taskFolder, folder: f}, label, "", sk.Note)
						} else {
							const note = "stack has no data folders to mirror"
							addTask(destTask{kind: taskSkip, skipNote: note}, label, "", note)
						}
						continue
					}
					for _, sf := range sk.Folders {
						label := sk.Name + ": " + sf.Label
						note := firstNonEmpty(sf.Note, sk.Note)
						f := runfile.Folder{
							Label:      label,
							Path:       sf.Path,
							RemotePath: sf.RemotePath,
							Excludes:   sf.Excludes,
							SizeOnly:   sf.SizeOnly,
							Fail:       firstNonEmpty(sk.Fail, sf.Fail),
							Note:       note,
						}
						addTask(destTask{kind: taskFolder, folder: f}, label, sf.Path, note)
					}
				}
				for _, f := range spec.Folders {
					addTask(destTask{kind: taskFolder, folder: f}, f.Label, f.Path, f.Note)
				}
				if spec.Server != nil {
					label := firstNonEmpty(spec.Server.Label, "Server")
					const note = "server settings are backed up to restic destinations only"
					addTask(destTask{kind: taskSkip, skipNote: note}, label, "", note)
				}
			}
		}
		plans[di] = p
	}
	return st, plans
}

// run does the whole run and returns its result. A panic anywhere below is
// recorded as the run's error; the state file is final either way.
func (r *runner) run(ctx context.Context) (result string) {
	defer func() {
		if p := recover(); p != nil {
			r.log.printf("panic: %v\n%s", p, debug.Stack())
			result = r.finish(ctx, fmt.Sprintf("runner panic: %v", p))
		}
	}()
	for d := range r.spec.Destinations {
		if ctx.Err() != nil {
			break
		}
		r.destination(ctx, d)
	}
	return r.finish(ctx, "")
}

// finish closes every open item, sets the run's result and writes the last
// state. forced is a run-level error that makes the run a failure.
func (r *runner) finish(ctx context.Context, forced string) string {
	cancelled := ctx.Err() != nil
	now := r.now()
	var result string
	r.track.do(func(st *runfile.State) {
		total, good, bad := 0, 0, 0
		firstErr := ""
		for i := range st.Items {
			it := &st.Items[i]
			if it.Result == runfile.ResultPending || it.Result == runfile.ResultRunning {
				it.Result = runfile.ResultSkipped
				if cancelled && forced == "" {
					it.Result = runfile.ResultCancelled
				}
				if it.Error == "" {
					it.Error = "the run stopped before this was done"
				}
				if it.StartedAt != nil {
					it.FinishedAt = &now
				}
			}
			if it.Result == runfile.ResultSkipped && it.Error == "" {
				continue // left out on purpose (a preview's restic destination)
			}
			total++
			switch it.Result {
			case runfile.ResultSuccess:
				good++
			default:
				bad++
				if firstErr == "" && it.Error != "" {
					firstErr = itemName(it) + ": " + it.Error
				}
			}
		}
		switch {
		case forced != "":
			st.Result, st.Error = runfile.ResultFailure, forced
		case cancelled:
			st.Result, st.Error = runfile.ResultCancelled, "the run was stopped"
		case bad == 0:
			st.Result = runfile.ResultSuccess
		default:
			st.Result = runfile.ResultPartial
			if !anyCopied(st.Items) {
				st.Result = runfile.ResultFailure
			}
			st.Error = fmt.Sprintf("%d of %d items did not succeed; first: %s", bad, total, firstErr)
		}
		st.Progress = nil
		st.FinishedAt = &now
		result = st.Result
	})
	r.track.close()
	return result
}

// anyCopied reports whether at least one folder reached a destination, fully
// or in part. With no folders at all, a reachable destination counts.
func anyCopied(items []runfile.Item) bool {
	folders := false
	for _, it := range items {
		if it.Kind != runfile.ItemFolder {
			continue
		}
		folders = true
		if it.Result == runfile.ResultSuccess || it.Result == runfile.ResultPartial {
			return true
		}
	}
	if folders {
		return false
	}
	for _, it := range items {
		if it.Result == runfile.ResultSuccess {
			return true
		}
	}
	return false
}

func itemName(it *runfile.Item) string {
	if it.Kind == runfile.ItemFolder {
		return it.Label + " → " + it.Destination
	}
	return it.Destination
}

// destination checks one destination, copies every item to it and, for
// restic, prunes. A destination that cannot be reached skips its items;
// the next destination still runs.
func (r *runner) destination(ctx context.Context, d int) {
	dest := r.spec.Destinations[d]
	plan := r.plans[d]
	di := plan.destIdx
	mode := r.spec.EffectiveMode()
	r.start(di)

	if mode == runfile.ModeRestoreStacks {
		if dest.Kind != runfile.KindRestic {
			r.fail(di, "only restic destinations can be restored")
			r.skipTasks(plan, "only restic destinations can be restored")
			return
		}
		rt := &resticTool{r: r, dest: dest}
		defer rt.cleanup()
		if err := rt.setup(); err != nil {
			r.fail(di, err.Error())
			r.skipTasks(plan, "the destination could not be prepared")
			return
		}
		var files, bytes int64
		for _, tk := range plan.tasks {
			if ctx.Err() != nil {
				return
			}
			r.start(tk.itemIdx)
			rf := tk.restoreFolder
			label := firstNonEmpty(rf.Label, rf.Key)
			r.track.progress(func(st *runfile.State) {
				st.Progress = &runfile.Progress{Destination: dest.Name, Folder: label}
			})
			out := rt.restoreStackFolder(ctx, r.spec.RestoreStacks.SnapshotID, rf)
			if ctx.Err() != nil {
				return
			}
			files += out.files
			bytes += out.bytes
			r.end(tk.itemIdx, out)
		}
		r.end(di, outcome{result: runfile.ResultSuccess, files: files, bytes: bytes})
		return
	}

	if mode == runfile.ModeCheckRepo {
		if dest.Kind != runfile.KindRestic {
			r.fail(di, "only restic destinations support repository checks")
			return
		}
		rt := &resticTool{r: r, dest: dest}
		defer rt.cleanup()
		if err := rt.checkRepo(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			r.fail(di, err.Error())
			return
		}
		r.end(di, outcome{result: runfile.ResultSuccess})
		return
	}

	if mode == runfile.ModePreview && dest.Kind == runfile.KindRestic {
		const note = "restic destinations are not previewed"
		r.track.do(func(st *runfile.State) {
			st.Items[di].Result, st.Items[di].Note = runfile.ResultSkipped, note
			for _, tk := range plan.tasks {
				it := &st.Items[tk.itemIdx]
				it.Result, it.Note = runfile.ResultSkipped, note
			}
		})
		return
	}

	var tool tool
	switch dest.Kind {
	case runfile.KindRclone:
		tool = &rcloneTool{r: r, dest: dest}
	case runfile.KindRestic:
		tool = &resticTool{r: r, dest: dest}
	default:
		r.fail(di, fmt.Sprintf("unknown destination kind %q", dest.Kind))
		r.skipTasks(plan, "destination kind is not supported by this runner")
		return
	}
	defer tool.cleanup()

	note, err := tool.prepare(ctx, mode == runfile.ModeCheckOnly)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		r.fail(di, err.Error())
		r.skipTasks(plan, "the destination could not be reached")
		return
	}
	if mode == runfile.ModeCheckOnly {
		r.end(di, outcome{result: runfile.ResultSuccess, note: note})
		return
	}

	var files, bytes int64
	for _, tk := range plan.tasks {
		if ctx.Err() != nil {
			return
		}
		if tk.kind == taskSkip {
			r.track.do(func(st *runfile.State) {
				st.Items[tk.itemIdx].Result = runfile.ResultSkipped
				st.Items[tk.itemIdx].Note = tk.skipNote
			})
			continue
		}
		r.start(tk.itemIdx)
		var out outcome
		switch tk.kind {
		case taskFolder:
			out = r.folder(ctx, tool, dest, tk.folder)
		case taskStack:
			out = r.stack(ctx, tool, dest, tk.stack)
		case taskServer:
			out = r.server(ctx, tool, dest, tk.server)
		}
		if ctx.Err() != nil {
			return // finish marks it skipped
		}
		files += out.files
		bytes += out.bytes
		r.end(tk.itemIdx, out)
	}

	out := outcome{result: runfile.ResultSuccess, files: files, bytes: bytes}
	if err := tool.finish(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		out.result, out.err = runfile.ResultFailure, err.Error()
	}
	if r.spec.ReadSummary && dest.Kind == runfile.KindRestic {
		if rt, ok := tool.(*resticTool); ok {
			if servers, err := rt.readSummary(ctx); err == nil {
				out.summary = &servers
			} else if ctx.Err() == nil {
				r.log.printf("restic: read summary after run: %v", err)
			}
		}
	}
	r.end(di, out)
}

// outcome is how one item ended.
type outcome struct {
	result string
	files  int64
	bytes  int64
	err    string
	note   string
	// snapshotID is the restic snapshot this item made, when it made one.
	snapshotID string
	// preview is what a run would do; a preview's folders only.
	preview *runfile.Preview
	// summary is the refreshed per-server snapshot summary of a restic destination.
	summary *[]runfile.ServerSummary
}

func failed(format string, a ...any) outcome {
	return outcome{result: runfile.ResultFailure, err: fmt.Sprintf(format, a...)}
}

// folder runs the checks that need no tool, then the copy.
func (r *runner) folder(ctx context.Context, t tool, dest runfile.Destination, f runfile.Folder) outcome {
	if f.Fail != "" {
		return failed("%s", f.Fail)
	}
	if err := checkSource(f.Path, r.spec.PoolMounts); err != nil {
		return failed("%s", err)
	}
	if dest.Kind == runfile.KindRclone && dest.DeleteRemoved {
		empty, err := dirEmpty(f.Path)
		if err != nil {
			return failed("%s", err)
		}
		if empty {
			return failed("%s is empty; copying it would delete everything at the destination", f.Path)
		}
	}
	r.track.progress(func(st *runfile.State) {
		st.Progress = &runfile.Progress{Destination: dest.Name, Folder: f.Label}
	})
	if r.spec.EffectiveMode() == runfile.ModePreview {
		rt, ok := t.(*rcloneTool)
		if !ok {
			return failed("this destination kind cannot be previewed")
		}
		return rt.preview(ctx, f)
	}
	return t.copy(ctx, f)
}

// stack checks a stack's folders and runs a single restic snapshot of
// /homelab/stack.json and /stack/<key>/... from StageDir.
func (r *runner) stack(ctx context.Context, t tool, dest runfile.Destination, sk runfile.Stack) outcome {
	if sk.Fail != "" {
		return failed("%s", sk.Fail)
	}
	rt, ok := t.(*resticTool)
	if !ok {
		return failed("stack snapshots require a restic destination")
	}
	for _, sf := range sk.Folders {
		if sf.Fail != "" {
			return failed("%s: %s", sf.Label, sf.Fail)
		}
		if err := checkSource(sf.Path, r.spec.PoolMounts); err != nil {
			return failed("%s", err)
		}
	}
	label := firstNonEmpty(sk.Label, sk.Name)
	r.track.progress(func(st *runfile.State) {
		st.Progress = &runfile.Progress{Destination: dest.Name, Folder: label}
	})
	return rt.copyStack(ctx, sk)
}

// server runs a single restic snapshot of /homelab/server.json from StageDir.
func (r *runner) server(ctx context.Context, t tool, dest runfile.Destination, srv runfile.Server) outcome {
	if srv.Fail != "" {
		return failed("%s", srv.Fail)
	}
	rt, ok := t.(*resticTool)
	if !ok {
		return failed("server snapshots require a restic destination")
	}
	label := firstNonEmpty(srv.Label, "Server")
	r.track.progress(func(st *runfile.State) {
		st.Progress = &runfile.Progress{Destination: dest.Name, Folder: label}
	})
	return rt.copyServer(ctx, srv)
}

func (r *runner) start(i int) {
	now := r.now()
	r.track.do(func(st *runfile.State) {
		st.Items[i].Result = runfile.ResultRunning
		st.Items[i].StartedAt = &now
	})
}

func (r *runner) end(i int, out outcome) {
	now := r.now()
	r.track.do(func(st *runfile.State) {
		it := &st.Items[i]
		it.Result, it.Files, it.Bytes, it.Error = out.result, out.files, out.bytes, out.err
		it.SnapshotID = out.snapshotID
		it.Preview = out.preview
		it.Summary = out.summary
		if out.note != "" {
			it.Note = out.note
		}
		if it.StartedAt == nil {
			it.StartedAt = &now
		}
		it.FinishedAt = &now
		if it.Kind == runfile.ItemFolder {
			st.Progress = nil
		}
	})
}

func (r *runner) fail(i int, msg string) { r.end(i, outcome{result: runfile.ResultFailure, err: msg}) }

func (r *runner) skipTasks(plan destPlan, why string) {
	r.track.do(func(st *runfile.State) {
		for _, tk := range plan.tasks {
			it := &st.Items[tk.itemIdx]
			it.Result, it.Error = runfile.ResultSkipped, why
		}
	})
}

// tool is one destination kind's way of doing the three steps.
type tool interface {
	// prepare writes the tool's files and checks the destination is reachable.
	// With checkOnly it changes nothing there; note is something worth telling
	// the operator about a destination that is fine.
	prepare(ctx context.Context, checkOnly bool) (note string, err error)
	copy(ctx context.Context, f runfile.Folder) outcome
	// finish runs what follows the folders (restic's prune).
	finish(ctx context.Context) error
	// cleanup removes the files prepare wrote.
	cleanup()
}
