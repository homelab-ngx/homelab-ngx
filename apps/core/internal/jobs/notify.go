package jobs

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

// UseNotifier connects Jobs to the notifications subsystem so failed, partial,
// and interrupted jobs notify once with exact attempt links, confirmed
// recoveries resolve open problems, and read status stays shared both ways.
func (s *Service) UseNotifier(n *notifications.Notifier) {
	s.notifyMu.Lock()
	s.notify = n
	s.notifyMu.Unlock()
	if n != nil {
		n.SetOnMarkRead(s.markReadFromNotifications)
	}
}

func (s *Service) notifier() *notifications.Notifier {
	s.notifyMu.RLock()
	n := s.notify
	s.notifyMu.RUnlock()
	return n
}

func effectiveJobSeverity(state JobState, stored JobSeverity, items []JobItem) JobSeverity {
	sev := DefaultSeverityForState(state)
	if stored.Valid() {
		sev = HighestSeverity(sev, stored)
	}
	if len(items) > 0 {
		for _, item := range items {
			itemSev := item.Severity
			if !itemSev.Valid() {
				itemSev = DefaultSeverityForItemState(item.State)
			}
			sev = HighestSeverity(sev, itemSev)
		}
	}
	return sev
}

func defaultProblemKey(r store.Job) string {
	switch r.Action {
	case "backup.run":
		if r.TargetID != "" {
			return "backup:" + r.TargetID
		}
	case "backup.check":
		if r.TargetID != "" {
			return "backup-dest-check:" + r.TargetID
		}
	case "stack.install", "stack.update", "stack.rollback":
		if r.TargetID != "" {
			return "stack:" + r.TargetID
		}
	case "draft.build":
		if r.TargetID != "" {
			return "draft:" + r.TargetID
		}
	case "storage.disk_remove":
		if r.TargetID != "" {
			return "disk-remove:" + r.TargetID
		}
	case "audit.run":
		return "security:audit"
	case "system.boot_stacks":
		if r.BootID != "" {
			return "boot-stacks:" + r.BootID
		}
	}
	return fmt.Sprintf("job:%d", r.ID)
}

func (s *Service) notifyFinished(ctx context.Context, job Job) {
	n := s.notifier()
	if n == nil {
		return
	}
	// Successful jobs stay quiet by default; if they resolve an open problem,
	// close that problem while preserving earlier failed attempts.
	if job.State == StateCompleted {
		if job.ProblemKey != "" {
			if _, err := n.ResolveJob(ctx, job.ProblemKey, job.ID); err != nil {
				s.log.Warn("failed to resolve job problem", "job", job.ID, "problem_key", job.ProblemKey, "error", err)
			}
		}
		return
	}
	// Canceled jobs stay quiet by default.
	if !job.State.IsFailure() {
		return
	}

	prob := buildJobProblem(job)
	if _, err := n.Report(ctx, prob); err != nil {
		s.log.Warn("failed to report job failure notification", "job", job.ID, "problem_key", prob.Key, "error", err)
	}
}

func (s *Service) markReadFromNotifications(ctx context.Context, jobIDs []int64, problemKeys []string) {
	seenIDs := make(map[int64]bool, len(jobIDs))
	cleanIDs := make([]int64, 0, len(jobIDs))
	for _, id := range jobIDs {
		if id > 0 && !seenIDs[id] {
			seenIDs[id] = true
			cleanIDs = append(cleanIDs, id)
		}
	}
	seenKeys := make(map[string]bool, len(problemKeys))
	cleanKeys := make([]string, 0, len(problemKeys))
	for _, key := range problemKeys {
		k := strings.TrimSpace(key)
		if k != "" && !seenKeys[k] {
			seenKeys[k] = true
			cleanKeys = append(cleanKeys, k)
		}
	}
	if len(cleanIDs) == 0 && len(cleanKeys) == 0 {
		return
	}

	nowMS := s.now().UnixMilli()
	updated := make(map[int64]bool)
	var updatedIDs []int64

	err := s.st.Tx(ctx, func(q *store.Queries) error {
		for _, id := range cleanIDs {
			n, err := q.MarkJobRead(ctx, store.MarkJobReadParams{
				ReadAt:    &nowMS,
				UpdatedAt: nowMS,
				ID:        id,
			})
			if err != nil {
				return fmt.Errorf("mark job %d read: %w", id, err)
			}
			if n > 0 && !updated[id] {
				updated[id] = true
				updatedIDs = append(updatedIDs, id)
			}
		}

		for _, k := range cleanKeys {
			ids, err := q.ListUnreadJobIDsByProblemKey(ctx, k)
			if err != nil {
				return fmt.Errorf("list unread jobs for problem %q: %w", k, err)
			}
			if len(ids) == 0 {
				continue
			}
			if _, err := q.MarkJobsReadByProblemKey(ctx, store.MarkJobsReadByProblemKeyParams{
				ReadAt:     &nowMS,
				UpdatedAt:  nowMS,
				ProblemKey: k,
			}); err != nil {
				return fmt.Errorf("mark jobs read for problem %q: %w", k, err)
			}
			for _, id := range ids {
				if !updated[id] {
					updated[id] = true
					updatedIDs = append(updatedIDs, id)
				}
			}
		}
		return nil
	})
	if err != nil {
		s.log.Warn("failed to sync notification read to jobs", "error", err)
		return
	}

	for _, id := range updatedIDs {
		if job, err := s.Get(ctx, id); err == nil {
			s.publish(job)
		}
	}
}

func buildJobProblem(job Job) notifications.Problem {
	jobID := job.ID
	level := notifications.SeverityLevel(job.Severity)
	if !level.Valid() {
		level = notifications.SeverityLevel(DefaultSeverityForState(job.State))
	}
	errMsg := ""
	if job.Error != nil {
		errMsg = strings.TrimSpace(job.Error.Message)
	}
	target := jobTargetDisplay(job)
	action := jobActionDisplay(job.Action)
	key := job.ProblemKey
	if key == "" {
		key = fmt.Sprintf("job:%d", job.ID)
	}
	prob := notifications.Problem{
		Key:      key,
		Path:     fmt.Sprintf("/jobs?job=%d", job.ID),
		Event:    eventForJob(job),
		Severity: notifications.Alert,
		Level:    level,
		JobID:    &jobID,
	}

	if len(job.Items) > 0 {
		affected := affectedItemLabels(job.Items)
		failedCount := len(affected)
		if failedCount == 0 {
			failedCount = len(job.Items)
		}
		itemsText := strings.Join(affected, ", ")
		detailParts := []string{}
		if itemsText != "" {
			detailParts = append(detailParts, "Affected: "+itemsText)
		}
		if errMsg != "" {
			detailParts = append(detailParts, errMsg)
		} else if firstErr := firstItemError(job.Items); firstErr != "" {
			detailParts = append(detailParts, firstErr)
		}
		prob.Detail = strings.Join(detailParts, ". ")
		prob.Fields = notifications.Fields{
			"job_id":       strconv.FormatInt(job.ID, 10),
			"action":       action,
			"target":       target,
			"failed_count": strconv.Itoa(failedCount),
			"total_count":  strconv.Itoa(len(job.Items)),
		}
		if itemsText != "" {
			prob.Fields["items"] = itemsText
		}
		if errMsg != "" {
			prob.Fields["error"] = errMsg
		}
		switch job.State {
		case StatePartiallyCompleted:
			prob.Code = notifications.CodeJobPartial
			prob.Title = fmt.Sprintf("%s partially completed (%d of %d failed)", action, failedCount, len(job.Items))
		case StateInterrupted:
			prob.Code = notifications.CodeJobInterrupted
			prob.Title = fmt.Sprintf("%s interrupted", action)
		default:
			prob.Code = notifications.CodeJobGroupFailed
			prob.Title = fmt.Sprintf("%s failed (%d of %d affected)", action, failedCount, len(job.Items))
		}
		return prob
	}

	// Single-target jobs: reuse established notification codes where they fit.
	fields := notifications.Fields{
		"job_id": strconv.FormatInt(job.ID, 10),
	}
	if errMsg != "" {
		fields["error"] = errMsg
	}

	if job.State == StateInterrupted {
		fields["action"] = action
		fields["target"] = target
		prob.Code = notifications.CodeJobInterrupted
		prob.Fields = fields
		prob.Title = fmt.Sprintf("%s interrupted: %s", action, target)
		prob.Detail = errMsg
		return prob
	}

	switch job.Action {
	case "backup.run":
		fields["backup"] = target
		prob.Code = notifications.CodeBackupFailed
		prob.Fields = fields
		if job.State == StatePartiallyCompleted {
			prob.Title = "Backup partially completed: " + target
		} else {
			prob.Title = "Backup failed: " + target
		}
		prob.Detail = errMsg
		return prob
	case "backup.check":
		fields["destination"] = target
		prob.Code = notifications.CodeBackupCheckFailed
		prob.Fields = fields
		prob.Title = "Backup repository check failed: " + target
		prob.Detail = errMsg
		return prob
	case "stack.install":
		fields["stack"] = target
		prob.Code = notifications.CodeStackInstallFailed
		prob.Fields = fields
		prob.Title = "Stack " + target + " install failed"
		prob.Detail = errMsg
		return prob
	case "stack.update":
		fields["stack"] = target
		if job.State == StateRolledBack {
			prob.Code = notifications.CodeStackUpdateRolledBack
			prob.Title = "Stack " + target + " update rolled back"
		} else if job.OutcomeCode == "build_failed" {
			prob.Code = notifications.CodeStackBuildFailed
			prob.Title = "Stack " + target + " build failed"
		} else {
			prob.Code = notifications.CodeStackUpdateFailed
			prob.Title = "Stack " + target + " update failed"
		}
		prob.Fields = fields
		prob.Detail = errMsg
		return prob
	case "stack.rollback":
		fields["stack"] = target
		prob.Code = notifications.CodeStackRollbackFailed
		prob.Fields = fields
		prob.Title = "Stack " + target + " rollback failed"
		prob.Detail = errMsg
		return prob
	case "storage.disk_remove":
		fields["disk"] = target
		prob.Code = notifications.CodeDiskRemovalFailed
		prob.Fields = fields
		prob.Title = "Disk " + target + " removal failed"
		prob.Detail = errMsg
		return prob
	case "audit.run":
		prob.Code = notifications.CodeSecurityAuditFailed
		prob.Fields = fields
		if job.State == StatePartiallyCompleted {
			prob.Title = "Security audit partially completed"
		} else {
			prob.Title = "Security audit failed"
		}
		prob.Detail = errMsg
		return prob
	case "update.download":
		prob.Code = notifications.CodeReleaseDownloadFailed
		prob.Fields = fields
		prob.Title = "Release download failed"
		prob.Detail = errMsg
		return prob
	case "update.build":
		prob.Code = notifications.CodeImageBuildFailed
		prob.Fields = fields
		prob.Title = "OS Image build failed"
		prob.Detail = errMsg
		return prob
	case "update.extension", "update.core":
		if job.State == StateRolledBack {
			prob.Code = notifications.CodeCoreUpdateRolledBack
			prob.Title = "Live Extension update rolled back"
		} else {
			prob.Code = notifications.CodeCoreUpdateFailed
			prob.Title = "Live Extension update failed"
		}
		prob.Fields = fields
		prob.Detail = errMsg
		return prob
	case "update.image", "update.host", "update.install":
		if job.State == StateRolledBack {
			prob.Code = notifications.CodeHostUpdateRolledBack
			prob.Title = "Host update rolled back"
		} else {
			prob.Code = notifications.CodeHostUpdateFailed
			prob.Title = "Host update failed"
		}
		prob.Fields = fields
		prob.Detail = errMsg
		return prob
	}

	fields["action"] = action
	fields["target"] = target
	if job.State == StatePartiallyCompleted {
		prob.Code = notifications.CodeJobPartial
		prob.Title = fmt.Sprintf("%s partially completed: %s", action, target)
	} else {
		prob.Code = notifications.CodeJobFailed
		prob.Title = fmt.Sprintf("%s failed: %s", action, target)
	}
	prob.Fields = fields
	prob.Detail = errMsg
	return prob
}

func eventForJob(job Job) string {
	switch job.Feature {
	case "backups":
		if job.Action == "backup.check" {
			return "backup.check_failed"
		}
		return "backup.failed"
	case "restore":
		return "restore.failed"
	case "stacks":
		return job.Action
	case "drafts":
		return "draft.build"
	case "updates":
		if job.Action == "update.build" {
			return "host.rebuild"
		}
		return "core.update"
	case "storage":
		return "storage.disk"
	case "audit":
		return "security.audit"
	case "system":
		return "service.boot"
	default:
		return job.Action
	}
}

func affectedItemLabels(items []JobItem) []string {
	var out []string
	for _, it := range items {
		switch it.State {
		case ItemFailed, ItemInterrupted, ItemUnknown:
			lbl := strings.TrimSpace(it.Label)
			if lbl == "" {
				lbl = it.Key
			}
			out = append(out, lbl)
		}
	}
	return out
}

func firstItemError(items []JobItem) string {
	for _, it := range items {
		if it.Error != nil && strings.TrimSpace(it.Error.Message) != "" {
			return strings.TrimSpace(it.Error.Message)
		}
	}
	return ""
}

func jobTargetDisplay(job Job) string {
	if s := strings.TrimSpace(job.Target.Label); s != "" {
		return s
	}
	if s := strings.TrimSpace(job.Target.ID); s != "" {
		return s
	}
	if s := strings.TrimSpace(job.Target.Kind); s != "" {
		return s
	}
	return "Host"
}

func jobActionDisplay(action string) string {
	switch action {
	case "stack.install":
		return "Install Stack"
	case "stack.update":
		return "Update Stack"
	case "stack.rollback":
		return "Roll Back Stack"
	case "stack.bulk_start":
		return "Start Stacks"
	case "stack.bulk_stop":
		return "Stop Stacks"
	case "stack.bulk_restart":
		return "Restart Stacks"
	case "stack.bulk_update":
		return "Update Stacks"
	case "draft.build":
		return "Build Draft"
	case "backup.run":
		return "Backup Run"
	case "backup.preview":
		return "Backup Preview"
	case "backup.check":
		return "Check Destination"
	case "restore.stack":
		return "Restore Stack"
	case "restore.stacks":
		return "Restore Stacks"
	case "restore.server", "restore.settings":
		return "Restore Server Settings"
	case "update.download":
		return "Download Host Update"
	case "update.build":
		return "Build Host Update"
	case "update.extension", "update.core":
		return "Live Extension Update"
	case "update.image":
		return "OS Image Update"
	case "update.host", "update.install":
		return "Host Update"
	case "storage.subvolume_delete":
		return "Delete Subvolume"
	case "storage.disk_remove":
		return "Remove Disk"
	case "audit.run":
		return "Security Audit"
	case "system.boot_stacks":
		return "Starting Stacks"
	case "power.reboot":
		return "Reboot Host"
	case "power.poweroff":
		return "Shut Down Host"
	default:
		return action
	}
}
