package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/jobs"
)

// jobFollowPoll and jobFollowWait control reconnection while following a job
// across a daemon restart; vars so tests can shorten them.
var (
	jobFollowPoll = 2 * time.Second
	jobFollowWait = 10 * time.Minute
)

func jobsCmd() *cli.Command {
	listFlags := []cli.Flag{
		&cli.BoolFlag{Name: "active", Usage: "show only queued and running jobs"},
		&cli.BoolFlag{Name: "failed", Usage: "show only failed, partially completed, rolled back, interrupted, and unknown jobs"},
		&cli.StringFlag{Name: "state", Usage: "filter by exact state code (queued, running, completed, partially_completed, rolled_back, failed, canceled, interrupted, unknown)"},
		&cli.StringFlag{Name: "feature", Usage: "filter by feature domain (stacks, drafts, backups, restore, updates, storage, audit, system)"},
		&cli.Int64Flag{Name: "before", Usage: "return only jobs with an ID lower than this"},
		&cli.IntFlag{Name: "limit", Usage: "maximum number of jobs to return (1-200)", Value: 50},
	}
	return &cli.Command{
		Name:  "jobs",
		Usage: "List, inspect, and follow durable jobs across the host",
		Description: "Reads the daemon's durable job history over its local socket. " +
			"Put --json before the command for machine-readable JSON on stdout " +
			"(JobListResponse for list, Job for show and follow).",
		Flags: listFlags,
		Action: func(c *cli.Context) error {
			return runJobsList(c)
		},
		Subcommands: []*cli.Command{
			{
				Name:   "list",
				Usage:  "List jobs newest first (same as 'homelab jobs')",
				Flags:  listFlags,
				Action: runJobsList,
			},
			{
				Name:      "show",
				Usage:     "Show details, items, links, and retry chain for one job",
				ArgsUsage: "<id>",
				Action:    runJobsShow,
			},
			{
				Name:      "follow",
				Usage:     "Follow one job until it finishes (exits 0 on completed, 1 otherwise)",
				ArgsUsage: "<id>",
				Description: "Streams live updates for a job and reconnects if the daemon restarts. " +
					"Stopping this command ends only the watch. With --json, prints the finished Job object on stdout.",
				Action: runJobsFollow,
			},
			{
				Name:      "cancel",
				Usage:     "Cancel a queued job, or a running job when safe to stop",
				ArgsUsage: "<id>",
				Description: "Cancels a queued job before it starts, or stops a running job when its feature allows safe cancellation. " +
					"With --json, prints the updated Job object on stdout.",
				Action: runJobsCancel,
			},
			{
				Name:      "close-problem",
				Usage:     "Close the open problem a failed job is part of",
				ArgsUsage: "<id>",
				Description: "The problem stops counting as open and the job stays in history, marked closed. " +
					"Nothing is retried. A later failure opens a new problem. With --json, prints the updated Job object on stdout.",
				Action: runJobsCloseProblem,
			},
			{
				Name:      "retry",
				Usage:     "Retry a finished job as a new linked attempt",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "follow", Usage: "follow the new attempt until it finishes"},
				},
				Description: "Rechecks authorization and prerequisites, then queues a new job linked to the earlier attempt. " +
					"With --json, prints the new Job object on stdout (or the finished Job when --follow is set).",
				Action: runJobsRetry,
			},
		},
	}
}

func runJobsList(c *cli.Context) error {
	if c.Bool("active") && c.Bool("failed") {
		return fmt.Errorf("cannot combine --active and --failed")
	}
	q := url.Values{}
	switch {
	case c.Bool("active"):
		q.Set("filter", string(jobs.FilterActive))
	case c.Bool("failed"):
		q.Set("filter", string(jobs.FilterFailed))
	default:
		q.Set("filter", string(jobs.FilterAll))
	}
	if s := strings.TrimSpace(c.String("state")); s != "" {
		q.Set("state", s)
	}
	if f := strings.TrimSpace(c.String("feature")); f != "" {
		q.Set("feature", f)
	}
	if b := c.Int64("before"); b > 0 {
		q.Set("before", strconv.FormatInt(b, 10))
	}
	if lim := c.Int("limit"); lim > 0 {
		q.Set("limit", strconv.Itoa(lim))
	}

	resp, err := call[jobs.JobListResponse](c.Context, http.MethodGet, "/jobs?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(resp)
	}
	printJobsTable(os.Stdout, *resp, c.Bool("active"), c.Bool("failed"))
	return nil
}

func runJobsShow(c *cli.Context) error {
	id, err := parseJobID(c, "homelab jobs show <id>")
	if err != nil {
		return err
	}
	job, err := call[jobs.Job](c.Context, http.MethodGet, fmt.Sprintf("/jobs/%d", id), nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(job)
	}
	printJobDetail(os.Stdout, *job)
	return nil
}

func runJobsFollow(c *cli.Context) error {
	id, err := parseJobID(c, "homelab jobs follow <id>")
	if err != nil {
		return err
	}
	return followJobByID(c, id)
}

func runJobsCancel(c *cli.Context) error {
	id, err := parseJobID(c, "homelab jobs cancel <id>")
	if err != nil {
		return err
	}
	job, err := call[jobs.Job](c.Context, http.MethodPost, fmt.Sprintf("/jobs/%d/cancel", id), nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(job)
	}
	fmt.Fprintf(os.Stdout, "Job %d: %s\n", job.ID, job.State.DisplayLabel())
	if job.State.IsActive() {
		fmt.Fprintf(os.Stdout, "Cancellation requested. Follow with: homelab jobs follow %d\n", job.ID)
	}
	return nil
}

func runJobsCloseProblem(c *cli.Context) error {
	id, err := parseJobID(c, "homelab jobs close-problem <id>")
	if err != nil {
		return err
	}
	job, err := call[jobs.Job](c.Context, http.MethodPost, fmt.Sprintf("/jobs/%d/close-problem", id), nil)
	if err != nil {
		return err
	}
	if jsonFlag(c) {
		return printJSON(job)
	}
	fmt.Fprintf(os.Stdout, "Job %d: problem closed\n", job.ID)
	return nil
}

func runJobsRetry(c *cli.Context) error {
	args, bools := argsAndBools(c, "follow")
	if len(args) < 1 {
		return fmt.Errorf("usage: homelab jobs retry <id> [--follow]")
	}
	id, err := strconv.ParseInt(strings.TrimSpace(args[0]), 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("invalid job ID %q; expected a positive integer", args[0])
	}
	retried, err := call[jobs.Job](c.Context, http.MethodPost, fmt.Sprintf("/jobs/%d/retry", id), nil)
	if err != nil {
		return err
	}
	if bools["follow"] {
		return followJobByID(c, retried.ID)
	}
	if jsonFlag(c) {
		return printJSON(retried)
	}
	fmt.Fprintf(os.Stdout, "Job %d queued (attempt %d, retry of %d)\n", retried.ID, retried.Attempt, id)
	fmt.Fprintf(os.Stdout, "Follow with: homelab jobs follow %d\n", retried.ID)
	return nil
}

func followJobByID(c *cli.Context, id int64) error {
	cur, err := call[jobs.Job](c.Context, http.MethodGet, fmt.Sprintf("/jobs/%d", id), nil)
	if err != nil {
		return err
	}
	asJSON := jsonFlag(c)
	lastLine := ""
	printProgress := func(j jobs.Job) {
		if asJSON {
			return
		}
		line := jobFollowLine(j)
		if line != "" && line != lastLine {
			fmt.Fprintln(os.Stderr, line)
			lastLine = line
		}
	}

	printProgress(*cur)
	if cur.State.IsTerminal() {
		return finishJobFollow(c, *cur)
	}

	silentSince := time.Now()
	for {
		final, err := streamJobEvents(c.Context, id, func(j jobs.Job) {
			silentSince = time.Now()
			printProgress(j)
		})
		if err == nil && final != nil && final.State.IsTerminal() {
			return finishJobFollow(c, *final)
		}
		if c.Context.Err() != nil {
			return c.Context.Err()
		}
		// Stream dropped (for example during a daemon restart): poll until
		// the daemon answers again, then resume streaming if still active.
		select {
		case <-c.Context.Done():
			return c.Context.Err()
		case <-time.After(jobFollowPoll):
		}
		polled, perr := call[jobs.Job](c.Context, http.MethodGet, fmt.Sprintf("/jobs/%d", id), nil)
		if perr != nil {
			if !isUnreachable(perr) {
				return perr
			}
			if time.Since(silentSince) > jobFollowWait {
				return fmt.Errorf("daemon did not respond for %s: %w", jobFollowWait, perr)
			}
			continue
		}
		silentSince = time.Now()
		printProgress(*polled)
		if polled.State.IsTerminal() {
			return finishJobFollow(c, *polled)
		}
	}
}

func streamJobEvents(ctx context.Context, id int64, onJob func(jobs.Job)) (*jobs.Job, error) {
	sock := daemonSocket
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://unix/api/jobs/%d/stream", id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, check(resp.StatusCode, body)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var eventName string
	var dataLines []string
	var lastJob *jobs.Job

	flush := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		ev := eventName
		eventName = ""
		dataLines = nil
		switch ev {
		case "job", "":
			var j jobs.Job
			if err := json.Unmarshal([]byte(payload), &j); err != nil {
				return fmt.Errorf("decoding job event: %w", err)
			}
			lastJob = &j
			onJob(j)
			if j.State.IsTerminal() {
				return io.EOF
			}
		case "error":
			var se jobs.JobStreamError
			if json.Unmarshal([]byte(payload), &se) == nil && se.Message != "" {
				return fmt.Errorf("%s", se.Message)
			}
			return fmt.Errorf("job stream error: %s", payload)
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				if err == io.EOF {
					return lastJob, nil
				}
				return lastJob, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(v))
		}
	}
	if err := flush(); err != nil && err != io.EOF {
		return lastJob, err
	}
	if err := scanner.Err(); err != nil {
		return lastJob, err
	}
	return lastJob, nil
}

func finishJobFollow(c *cli.Context, j jobs.Job) error {
	if jsonFlag(c) {
		if err := printJSON(j); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(os.Stdout, "Job %d: %s\n", j.ID, j.State.DisplayLabel())
		if j.Error != nil && j.Error.Message != "" {
			fmt.Fprintf(os.Stdout, "Error: %s\n", j.Error.Message)
		}
	}
	if j.State != jobs.StateCompleted {
		return cli.Exit("", 1)
	}
	return nil
}

func parseJobID(c *cli.Context, usage string) (int64, error) {
	if err := requireArgs(c, 1, usage); err != nil {
		return 0, err
	}
	id, err := strconv.ParseInt(strings.TrimSpace(c.Args().First()), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid job ID %q; expected a positive integer", c.Args().First())
	}
	return id, nil
}

func printJobsTable(w io.Writer, resp jobs.JobListResponse, activeOnly, failedOnly bool) {
	if len(resp.Jobs) == 0 {
		switch {
		case activeOnly:
			fmt.Fprintln(w, "No active jobs.")
		case failedOnly:
			fmt.Fprintln(w, "No failed jobs.")
		default:
			fmt.Fprintln(w, "No jobs recorded.")
		}
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tACTION\tTARGET\tSTATE\tSTEP\tINITIATOR\tDURATION")
	for _, j := range resp.Jobs {
		target := jobTargetText(j.Target)
		step := j.Step
		if step == "" && j.Wait != nil {
			step = j.Wait.Code
		}
		if step == "" {
			step = "Not started"
			if j.State.IsTerminal() {
				step = "Finished"
			}
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
			j.ID,
			j.Action,
			target,
			j.State.DisplayLabel(),
			step,
			jobInitiatorText(j.Initiator),
			jobDurationText(j),
		)
	}
	_ = tw.Flush()
	if resp.HasMore {
		last := resp.Jobs[len(resp.Jobs)-1].ID
		fmt.Fprintf(w, "\nOlder jobs available: homelab jobs list --before %d\n", last)
	}
}

func printJobDetail(w io.Writer, j jobs.Job) {
	fmt.Fprintf(w, "ID:        %d\n", j.ID)
	fmt.Fprintf(w, "Feature:   %s\n", j.Feature)
	fmt.Fprintf(w, "Action:    %s\n", j.Action)
	fmt.Fprintf(w, "Target:    %s\n", jobTargetText(j.Target))
	fmt.Fprintf(w, "State:     %s\n", j.State.DisplayLabel())
	if j.OutcomeCode != "" {
		fmt.Fprintf(w, "Outcome:   %s\n", j.OutcomeCode)
	}
	fmt.Fprintf(w, "Initiator: %s\n", jobInitiatorText(j.Initiator))
	attempt := fmt.Sprintf("%d", j.Attempt)
	if j.RetryOf != nil {
		attempt += fmt.Sprintf(" (retry of %d)", *j.RetryOf)
	}
	fmt.Fprintf(w, "Attempt:   %s\n", attempt)
	if len(j.RetriedBy) > 0 {
		parts := make([]string, len(j.RetriedBy))
		for i, rid := range j.RetriedBy {
			parts[i] = strconv.FormatInt(rid, 10)
		}
		fmt.Fprintf(w, "Retries:   %s\n", strings.Join(parts, ", "))
	}
	switch {
	case j.ProblemClosedAt != nil:
		fmt.Fprintf(w, "Problem:   Closed %s\n", j.ProblemClosedAt.Local().Format(time.RFC3339))
	case j.ProblemOpen:
		fmt.Fprintf(w, "Problem:   Open (close with: homelab jobs close-problem %d)\n", j.ID)
	}
	if j.Step != "" {
		fmt.Fprintf(w, "Step:      %s\n", j.Step)
	}
	if j.Progress != nil {
		fmt.Fprintf(w, "Progress:  %s\n", jobProgressText(*j.Progress))
	}
	if j.Wait != nil {
		wait := j.Wait.Detail
		if wait == "" {
			wait = j.Wait.Code
		}
		if j.Wait.BlockingJobID != nil {
			wait += fmt.Sprintf(" (job %d)", *j.Wait.BlockingJobID)
		}
		fmt.Fprintf(w, "Waiting:   %s\n", wait)
	}
	if j.Error != nil {
		errText := j.Error.Message
		if j.Error.Code != "" {
			if errText != "" {
				errText += " [" + j.Error.Code + "]"
			} else {
				errText = j.Error.Code
			}
		}
		fmt.Fprintf(w, "Error:     %s\n", errText)
	}
	if j.Links.FeatureRecordKind != "" || j.Links.FeatureRecordID != "" {
		fmt.Fprintf(w, "Record:    %s %s\n", j.Links.FeatureRecordKind, j.Links.FeatureRecordID)
	}
	if j.Links.FeaturePath != "" {
		fmt.Fprintf(w, "Page:      %s\n", j.Links.FeaturePath)
	}
	if j.Links.LogUnit != "" {
		fmt.Fprintf(w, "Log Unit:  %s\n", j.Links.LogUnit)
	}
	if j.Links.LogPath != "" {
		fmt.Fprintf(w, "Log Path:  %s\n", j.Links.LogPath)
	}
	fmt.Fprintf(w, "Created:   %s\n", j.CreatedAt.Local().Format(time.RFC3339))
	if j.StartedAt != nil {
		fmt.Fprintf(w, "Started:   %s\n", j.StartedAt.Local().Format(time.RFC3339))
	}
	if j.FinishedAt != nil {
		fmt.Fprintf(w, "Finished:  %s\n", j.FinishedAt.Local().Format(time.RFC3339))
	}
	fmt.Fprintf(w, "Duration:  %s\n", jobDurationText(j))

	if len(j.Items) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Items:")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "  ITEM\tSTATE\tSTEP\tDETAIL")
		for _, item := range j.Items {
			label := item.Label
			if label == "" {
				label = item.Key
			}
			step := item.Step
			if step == "" {
				step = item.State.DisplayLabel()
			}
			detail := ""
			if item.Error != nil && item.Error.Message != "" {
				detail = item.Error.Message
			} else if item.State == jobs.ItemSkipped && step == "up_to_date" {
				detail = "Approved commit already applied"
			} else if item.Wait != nil {
				detail = item.Wait.Detail
				if detail == "" {
					detail = item.Wait.Code
				}
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", label, item.State.DisplayLabel(), step, detail)
		}
		_ = tw.Flush()
	}

	if j.State.IsActive() {
		fmt.Fprintf(w, "\nFollow with: homelab jobs follow %d\n", j.ID)
		if j.CanCancel {
			fmt.Fprintf(w, "Cancel with: homelab jobs cancel %d\n", j.ID)
		}
	} else if j.CanRetry {
		fmt.Fprintf(w, "\nRetry with: homelab jobs retry %d\n", j.ID)
	}
}

func jobFollowLine(j jobs.Job) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("Job %d: %s", j.ID, j.State.DisplayLabel()))
	if j.Step != "" {
		parts = append(parts, j.Step)
	}
	if j.Progress != nil {
		parts = append(parts, jobProgressText(*j.Progress))
	}
	if j.Wait != nil {
		w := j.Wait.Detail
		if w == "" {
			w = j.Wait.Code
		}
		if w != "" {
			parts = append(parts, w)
		}
	}
	return strings.Join(parts, " | ")
}

func jobTargetText(t jobs.JobTarget) string {
	if t.Label != "" {
		return t.Label
	}
	if t.ID != "" && t.Kind != "" {
		return t.Kind + ":" + t.ID
	}
	if t.ID != "" {
		return t.ID
	}
	if t.Kind != "" {
		return t.Kind
	}
	return "Host"
}

func jobInitiatorText(i jobs.JobInitiator) string {
	switch i.Kind {
	case jobs.InitiatorOperator:
		return "User"
	case jobs.InitiatorStack:
		if i.Name != "" {
			return "Stack " + i.Name
		}
		return "Stack"
	case jobs.InitiatorSchedule:
		if i.Name != "" {
			return "Schedule (" + i.Name + ")"
		}
		return "Schedule"
	case jobs.InitiatorSystem:
		if i.Name != "" {
			return "System (" + i.Name + ")"
		}
		return "System"
	default:
		return string(i.Kind)
	}
}

func jobProgressText(p jobs.JobProgress) string {
	if p.Kind == jobs.ProgressBytes {
		if p.Total != nil && *p.Total > 0 {
			pct := int(float64(p.Current) * 100 / float64(*p.Total))
			return fmt.Sprintf("%s / %s (%d%%)", fmtBytes(p.Current), fmtBytes(*p.Total), pct)
		}
		return fmtBytes(p.Current)
	}
	unit := string(p.Kind)
	if p.Total != nil && *p.Total > 0 {
		pct := int(float64(p.Current) * 100 / float64(*p.Total))
		return fmt.Sprintf("%d / %d %s (%d%%)", p.Current, *p.Total, unit, pct)
	}
	return fmt.Sprintf("%d %s", p.Current, unit)
}

func jobDurationText(j jobs.Job) string {
	if j.StartedAt == nil {
		return "Queued"
	}
	end := time.Now()
	if j.FinishedAt != nil {
		end = *j.FinishedAt
	}
	d := end.Sub(*j.StartedAt)
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return d.Round(time.Second).String()
}
