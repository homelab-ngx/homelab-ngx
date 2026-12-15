package sysupdates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/notifications"
)

const (
	deployNotifiedFile    = "core-deploy-notified"
	deployNotifiedCap     = 60
	deployBootstrapWindow = 15 * time.Minute
	deployUpdatesPath     = "/settings/updates"
)

// deployNotification builds the terminal notification for a finished update.
// Already-up-to-date no-ops and successful downloads are skipped (staged
// downloads are announced by notifyImageRelease instead).
func deployNotification(d CoreDeploy) (notifications.Message, bool) {
	switch d.Kind {
	case KindBuild:
		key := fmt.Sprintf("host-rebuild:%d", d.Id)
		switch d.Result {
		case DeployHealthy:
			if strings.HasPrefix(d.Phase, "Already") || strings.HasPrefix(d.Phase, "Up to date") {
				return notifications.Message{}, false
			}
			title := "OS Image built"
			if d.Version != "" {
				title = "OS Image " + d.Version + " built"
			}
			return notifications.Message{
				Severity: notifications.Info, Title: title, Body: d.Phase,
				Path: deployUpdatesPath, Event: "host.rebuild", Key: key,
				Code: notifications.CodeImageBuilt, Fields: versionFields(d.Version),
			}, true
		case DeployBuildFailed, DeployFailed, DeployInterrupted:
			return notifications.Message{
				Severity: notifications.Alert, Title: "OS Image build failed", Body: d.Reason,
				Path: deployUpdatesPath, Event: "host.rebuild", Key: key,
				Code: notifications.CodeImageBuildFailed, Fields: errorFields(d.Reason),
			}, true
		}

	case KindCoreUpdate:
		key := fmt.Sprintf("core-deploy:%d", d.Id)
		switch d.Result {
		case DeployHealthy:
			if strings.HasPrefix(d.Phase, "Already") {
				return notifications.Message{}, false
			}
			title := "Live Extension updated"
			if d.Version != "" {
				title = "Live Extension updated to " + d.Version
			}
			body := ""
			fields := versionFields(d.Version)
			if len(d.FailedUnits) > 0 {
				body = "Failed units: " + strings.Join(d.FailedUnits, ", ")
				if fields == nil {
					fields = notifications.Fields{}
				}
				fields["failed_units"] = strings.Join(d.FailedUnits, ",")
			}
			return notifications.Message{
				Severity: notifications.Info, Title: title, Body: body,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeCoreUpdated, Fields: fields,
			}, true
		case DeployRolledBack:
			return notifications.Message{
				Severity: notifications.Alert, Title: "Live Extension update rolled back", Body: d.Reason,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeCoreUpdateRolledBack, Fields: errorFields(d.Reason),
			}, true
		case DeployFailed, DeployInterrupted:
			return notifications.Message{
				Severity: notifications.Alert, Title: "Live Extension update failed", Body: d.Reason,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeCoreUpdateFailed, Fields: errorFields(d.Reason),
			}, true
		}

	case KindImageUpdate, KindInstall:
		key := fmt.Sprintf("core-deploy:%d", d.Id)
		switch d.Result {
		case DeployHealthy:
			if strings.HasPrefix(d.Phase, "Already") {
				return notifications.Message{}, false
			}
			if strings.Contains(d.Phase, "next reboot") {
				title := "OS Image update pending reboot"
				if d.Version != "" {
					title = "OS Image " + d.Version + " pending reboot"
				}
				fields := versionFields(d.Version)
				if fields == nil {
					fields = notifications.Fields{}
				}
				fields["reboot"] = "true"
				return notifications.Message{
					Severity: notifications.Info, Title: title, Body: d.Phase,
					Path: deployUpdatesPath, Event: "core.reboot_needed", Key: key,
					Code: notifications.CodeHostUpdateInstalled, Fields: fields,
				}, true
			}
			title := "Host update installed"
			if d.Version != "" {
				title = "Host update " + d.Version + " installed"
			}
			return notifications.Message{
				Severity: notifications.Info, Title: title, Body: d.Phase,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeHostUpdateInstalled, Fields: versionFields(d.Version),
			}, true
		case DeployRolledBack:
			return notifications.Message{
				Severity: notifications.Alert, Title: "Host update rolled back", Body: d.Reason,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeHostUpdateRolledBack, Fields: errorFields(d.Reason),
			}, true
		case DeployFailed, DeployInterrupted:
			return notifications.Message{
				Severity: notifications.Alert, Title: "Host update failed", Body: d.Reason,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeHostUpdateFailed, Fields: errorFields(d.Reason),
			}, true
		}

	case KindDownload:
		key := fmt.Sprintf("core-deploy:%d", d.Id)
		switch d.Result {
		case DeployFailed, DeployInterrupted:
			return notifications.Message{
				Severity: notifications.Alert, Title: "Release download failed", Body: d.Reason,
				Path: deployUpdatesPath, Event: "core.update", Key: key,
				Code: notifications.CodeReleaseDownloadFailed, Fields: errorFields(d.Reason),
			}, true
		}
	}
	return notifications.Message{}, false
}

// versionFields is a notification's fields for version, nil when it is unknown.
func versionFields(version string) notifications.Fields {
	if version == "" {
		return nil
	}
	return notifications.Fields{"version": version}
}

// errorFields is a notification's fields for a failure's reason, nil when there is none.
func errorFields(reason string) notifications.Fields {
	if reason == "" {
		return nil
	}
	return notifications.Fields{"error": reason}
}

func deployNotifiedPath(dir string) string {
	return filepath.Join(dir, deployNotifiedFile)
}

func loadNotifiedIDs(dir string) ([]int64, bool) {
	b, err := os.ReadFile(deployNotifiedPath(dir))
	if err != nil {
		return nil, false
	}
	var ids []int64
	if err := json.Unmarshal(b, &ids); err != nil {
		return nil, true
	}
	return ids, true
}

func saveNotifiedIDs(dir string, ids []int64) error {
	if ids == nil {
		ids = []int64{}
	}
	if len(ids) > deployNotifiedCap {
		ids = ids[len(ids)-deployNotifiedCap:]
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	path := deployNotifiedPath(dir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func markNotifiedID(dir string, id int64) {
	if dir == "" || id == 0 {
		return
	}
	ids, _ := loadNotifiedIDs(dir)
	if slices.Contains(ids, id) {
		return
	}
	ids = append(ids, id)
	if err := saveNotifiedIDs(dir, ids); err != nil {
		log.Warn("could not record notified update", "id", id, "error", err)
	}
}

func postDeployNotification(socket, dir string) func(context.Context, CoreDeploy) {
	if socket == "" {
		return nil
	}
	return func(ctx context.Context, d CoreDeploy) {
		if ids, _ := loadNotifiedIDs(dir); slices.Contains(ids, d.Id) {
			return
		}
		msg, ok := deployNotification(d)
		if !ok {
			markNotifiedID(dir, d.Id)
			return
		}
		payload, err := json.Marshal(notifications.NotifyRequest{
			Action:   notifications.Send,
			Severity: msg.Severity,
			Title:    msg.Title,
			Body:     msg.Body,
			Path:     msg.Path,
			Event:    msg.Event,
			Key:      msg.Key,
			Code:     msg.Code,
			Fields:   msg.Fields,
		})
		if err != nil {
			return
		}
		c := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socket)
				},
			},
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(pctx, http.MethodPost, "http://unix/api/notifications", bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusBadGateway {
			markNotifiedID(dir, d.Id)
		}
	}
}

// notifyFinishedDeploys emits notifications for completed deploys that
// core-deploy could not post directly (for example when a deploy restarted or
// rebooted the daemon before posting).
func (m *Module) notifyFinishedDeploys(ctx context.Context) {
	if m.notify == nil || m.dir == "" {
		return
	}
	m.ds.notifyMu.Lock()
	defer m.ds.notifyMu.Unlock()

	ids, exists := loadNotifiedIDs(m.dir)
	bootstrap := !exists
	if bootstrap {
		_ = saveNotifiedIDs(m.dir, ids)
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		seen[id] = true
	}

	list := m.deploys().load()
	now := m.now()
	for i := len(list) - 1; i >= 0; i-- {
		d := list[i]
		if d.Result == DeployRunning || seen[d.Id] {
			continue
		}
		if d.Kind == KindDownload && d.Result == DeployHealthy {
			markNotifiedID(m.dir, d.Id)
			m.notifyImageRelease(ctx)
			continue
		}
		if m.jobsService() != nil {
			markNotifiedID(m.dir, d.Id)
			continue
		}
		if bootstrap && (d.FinishedAt == nil || now.Sub(*d.FinishedAt) > deployBootstrapWindow) {
			markNotifiedID(m.dir, d.Id)
			continue
		}
		msg, ok := deployNotification(d)
		if !ok {
			markNotifiedID(m.dir, d.Id)
			continue
		}
		if _, err := m.notify.Send(ctx, msg); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
			log.Warn("update notification not sent", "id", d.Id, "error", err)
			continue
		}
		markNotifiedID(m.dir, d.Id)
	}
}
