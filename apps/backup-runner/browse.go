package main

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

const (
	browseMaxWorkers      = 4
	browseStackMaxFormat  = 1
	browseServerMaxFormat = 1
)

// browseStackMeta holds ONLY non-secret fields from /homelab/stack.json.
// Secrets (variables) are never read or returned during browse.
type browseStackMeta struct {
	Format         int                     `json:"format"`
	Stack          string                  `json:"stack"`
	Label          string                  `json:"label"`
	Source         string                  `json:"source"`
	Commit         string                  `json:"commit"`
	Nixpkgs        string                  `json:"nixpkgs"`
	NixpkgsRev     string                  `json:"nixpkgs_rev"`
	MinVersion     string                  `json:"min_version"`
	CoreVersion    string                  `json:"core_version"`
	ServerID       string                  `json:"server_id"`
	ServerName     string                  `json:"server_name"`
	Folders        []browseStackMetaFolder `json:"folders"`
	SkippedFolders []string                `json:"skipped_folders"`
}

type browseStackMetaFolder struct {
	Key           string `json:"key"`
	Label         string `json:"label"`
	Kind          string `json:"kind"`
	HostPath      string `json:"host_path"`
	Variable      string `json:"variable"`
	ContainerPath string `json:"container_path"`
	SnapshotPath  string `json:"snapshot_path"`
}

// browseServerMeta holds ONLY non-secret counts and header fields from
// /homelab/server.json. Secrets (destinations, credentials) are never returned.
type browseServerMeta struct {
	Format      int    `json:"format"`
	CoreVersion string `json:"core_version"`
	ServerID    string `json:"server_id"`
	ServerName  string `json:"server_name"`
	Backups     struct {
		Jobs []struct{} `json:"jobs"`
	} `json:"backups"`
	Notifications []struct{} `json:"notifications"`
	HostSettings  []struct{} `json:"host_settings"`
	Arrays        []struct{} `json:"arrays"`
	SSHKeys       struct {
		Keys []struct{} `json:"keys"`
	} `json:"ssh_keys"`
}

func (t *resticTool) browse(ctx context.Context, bs runfile.BrowseSpec) runfile.BrowseResult {
	switch bs.Mode {
	case runfile.BrowseModeServers, runfile.BrowseModeServer, runfile.BrowseModeStack, runfile.BrowseModeSnapshot:
	default:
		return runfile.BrowseResult{
			Status: runfile.StatusUnreachable,
			Error:  fmt.Sprintf("unknown browse mode %q", bs.Mode),
		}
	}
	if err := t.setup(); err != nil {
		return runfile.BrowseResult{Status: runfile.StatusUnreachable, Error: err.Error()}
	}
	if _, rerr := t.requireFormat2(ctx); rerr != nil {
		return runfile.BrowseResult{Status: rerr.status, Error: rerr.msg}
	}

	switch bs.Mode {
	case runfile.BrowseModeServers:
		return t.browseServers(ctx)
	case runfile.BrowseModeServer:
		return t.browseServer(ctx, bs.ServerID)
	case runfile.BrowseModeStack:
		return t.browseStack(ctx, bs.ServerID, bs.Stack)
	case runfile.BrowseModeSnapshot:
		return t.browseSnapshot(ctx, bs.Snapshot)
	default:
		return runfile.BrowseResult{Status: runfile.StatusUnreachable, Error: "unsupported browse mode"}
	}
}

func toBrowseSnapshot(snap resticSnapshot, backupName string) runfile.BrowseSnapshot {
	sz, files := snap.sizeAndFiles()
	return runfile.BrowseSnapshot{
		ID:      snap.fullID(),
		ShortID: snap.shortID(),
		Time:    snap.Time.UTC(),
		Backup:  backupName,
		Size:    sz,
		Files:   files,
	}
}

func sortSnapshotsNewest(list []runfile.BrowseSnapshot) {
	sort.Slice(list, func(i, j int) bool {
		if !list[i].Time.Equal(list[j].Time) {
			return list[i].Time.After(list[j].Time)
		}
		return list[i].ID > list[j].ID
	})
}

func (t *resticTool) browseServers(ctx context.Context) runfile.BrowseResult {
	snaps, rerr := t.snapshots(ctx, "")
	if rerr != nil {
		return runfile.BrowseResult{Status: rerr.status, Error: rerr.msg}
	}
	return runfile.BrowseResult{
		Status:  runfile.StatusOK,
		Servers: t.aggregateServers(ctx, snaps),
	}
}

func (t *resticTool) browseServer(ctx context.Context, serverID string) runfile.BrowseResult {
	if strings.TrimSpace(serverID) == "" {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: "server id is required"}
	}
	snaps, rerr := t.snapshots(ctx, serverID)
	if rerr != nil {
		return runfile.BrowseResult{Status: rerr.status, Error: rerr.msg}
	}
	if len(snaps) == 0 {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: fmt.Sprintf("server %q was not found in this destination", serverID)}
	}

	type stackAcc struct {
		name   string
		latest resticSnapshot
		count  int
	}
	type pathAcc struct {
		path  string
		snaps []runfile.BrowseSnapshot
	}
	stacksByName := map[string]*stackAcc{}
	pathsByPath := map[string]*pathAcc{}
	var serverSnaps []runfile.BrowseSnapshot
	var lastBackup time.Time

	for _, snap := range snaps {
		if snap.Time.After(lastBackup) {
			lastBackup = snap.Time
		}
		kind, stackName, customPath, backupName := snap.classifyTags()
		switch kind {
		case runfile.BrowseKindStack:
			a := stacksByName[stackName]
			if a == nil {
				stacksByName[stackName] = &stackAcc{name: stackName, latest: snap, count: 1}
			} else {
				a.count++
				if snap.Time.After(a.latest.Time) || (snap.Time.Equal(a.latest.Time) && snap.fullID() > a.latest.fullID()) {
					a.latest = snap
				}
			}
		case runfile.BrowseKindServer:
			serverSnaps = append(serverSnaps, toBrowseSnapshot(snap, backupName))
		case runfile.BrowseKindPath:
			p := pathsByPath[customPath]
			if p == nil {
				p = &pathAcc{path: customPath}
				pathsByPath[customPath] = p
			}
			p.snaps = append(p.snaps, toBrowseSnapshot(snap, backupName))
		}
	}
	sortSnapshotsNewest(serverSnaps)

	stackNames := make([]string, 0, len(stacksByName))
	for name := range stacksByName {
		stackNames = append(stackNames, name)
	}
	sort.Strings(stackNames)

	stacks := make([]runfile.BrowseStack, len(stackNames))
	stackMetaNames := make([]struct {
		serverName  string
		coreVersion string
		at          time.Time
	}, len(stackNames))

	// Read /homelab/stack.json for each stack's latest snapshot with bounded
	// concurrency so a server with dozens of stacks browses quickly.
	sem := make(chan struct{}, browseMaxWorkers)
	var wg sync.WaitGroup
	for i, name := range stackNames {
		acc := stacksByName[name]
		sz, _ := acc.latest.sizeAndFiles()
		stacks[i] = runfile.BrowseStack{
			Stack:            name,
			Label:            name,
			LastBackup:       acc.latest.Time.UTC(),
			Size:             sz,
			SnapshotCount:    acc.count,
			LatestSnapshotID: acc.latest.fullID(),
		}
		snapID := acc.latest.fullID()
		if snapID == "" {
			continue
		}
		wg.Add(1)
		go func(idx int, sid string, at time.Time) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			var meta browseStackMeta
			if !t.dumpJSON(ctx, sid, runfile.MetaStackFile, &meta) {
				return
			}
			if meta.Label != "" {
				stacks[idx].Label = meta.Label
			}
			stacks[idx].Commit = meta.Commit
			stacks[idx].CoreVersion = meta.CoreVersion
			stacks[idx].Nixpkgs = meta.Nixpkgs
			stacks[idx].NixpkgsRev = meta.NixpkgsRev
			stacks[idx].NewerFormat = meta.Format > browseStackMaxFormat
			stackMetaNames[idx].serverName = meta.ServerName
			stackMetaNames[idx].coreVersion = meta.CoreVersion
			stackMetaNames[idx].at = at
		}(i, snapID, acc.latest.Time)
	}
	wg.Wait()

	serverName := serverID
	coreVersion := ""
	var metaAt time.Time
	if len(serverSnaps) > 0 {
		var hdr snapshotMetaHeader
		if t.dumpJSON(ctx, serverSnaps[0].ID, runfile.MetaServerFile, &hdr) {
			if hdr.ServerName != "" {
				serverName = hdr.ServerName
			}
			if hdr.CoreVersion != "" {
				coreVersion = hdr.CoreVersion
			}
			metaAt = serverSnaps[0].Time
		}
	}
	for _, sm := range stackMetaNames {
		if sm.serverName == "" && sm.coreVersion == "" {
			continue
		}
		if sm.at.After(metaAt) || (serverName == serverID && sm.serverName != "") || (coreVersion == "" && sm.coreVersion != "") {
			if sm.serverName != "" {
				serverName = sm.serverName
			}
			if sm.coreVersion != "" {
				coreVersion = sm.coreVersion
			}
			if sm.at.After(metaAt) {
				metaAt = sm.at
			}
		}
	}

	paths := make([]runfile.BrowseCustomPath, 0, len(pathsByPath))
	for _, pa := range pathsByPath {
		sortSnapshotsNewest(pa.snaps)
		latest := pa.snaps[0]
		paths = append(paths, runfile.BrowseCustomPath{
			Path:             pa.path,
			LastBackup:       latest.Time,
			Size:             latest.Size,
			SnapshotCount:    len(pa.snaps),
			LatestSnapshotID: latest.ID,
			Snapshots:        pa.snaps,
		})
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].Path < paths[j].Path })

	if serverSnaps == nil {
		serverSnaps = []runfile.BrowseSnapshot{}
	}
	return runfile.BrowseResult{
		Status: runfile.StatusOK,
		Server: &runfile.BrowseServerDetail{
			ServerID:        serverID,
			ServerName:      serverName,
			CoreVersion:     coreVersion,
			LastBackup:      lastBackup.UTC(),
			Stacks:          stacks,
			ServerSnapshots: serverSnaps,
			Paths:           paths,
		},
	}
}

func (t *resticTool) browseStack(ctx context.Context, serverID, stackName string) runfile.BrowseResult {
	if strings.TrimSpace(serverID) == "" || strings.TrimSpace(stackName) == "" {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: "server id and stack name are required"}
	}
	snaps, rerr := t.snapshots(ctx, serverID)
	if rerr != nil {
		return runfile.BrowseResult{Status: rerr.status, Error: rerr.msg}
	}
	wantTag := "stack=" + stackName
	var list []runfile.BrowseSnapshot
	for _, snap := range snaps {
		if !hasTag(snap.Tags, wantTag) {
			continue
		}
		_, _, _, backupName := snap.classifyTags()
		list = append(list, toBrowseSnapshot(snap, backupName))
	}
	if len(list) == 0 {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: fmt.Sprintf("stack %q was not found on server %q", stackName, serverID)}
	}
	sortSnapshotsNewest(list)

	serverName := serverID
	label := stackName
	var meta browseStackMeta
	if t.dumpJSON(ctx, list[0].ID, runfile.MetaStackFile, &meta) {
		if meta.ServerName != "" {
			serverName = meta.ServerName
		}
		if meta.Label != "" {
			label = meta.Label
		}
	}
	return runfile.BrowseResult{
		Status: runfile.StatusOK,
		Stack: &runfile.BrowseStackDetail{
			ServerID:   serverID,
			ServerName: serverName,
			Stack:      stackName,
			Label:      label,
			Snapshots:  list,
		},
	}
}

func (t *resticTool) browseSnapshot(ctx context.Context, snapRef string) runfile.BrowseResult {
	snapRef = strings.TrimSpace(snapRef)
	if !runfile.ValidSnapshotID(snapRef) {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: fmt.Sprintf("invalid snapshot id %q", snapRef)}
	}
	// List homelab-ngx snapshots and match by full ID, short ID, or prefix so
	// non-homelab-ngx snapshots (D20) are never exposed and missing IDs never
	// masquerade as transport errors.
	snaps, rerr := t.snapshots(ctx, "")
	if rerr != nil {
		return runfile.BrowseResult{Status: rerr.status, Error: rerr.msg}
	}
	var matched []resticSnapshot
	lowerRef := strings.ToLower(snapRef)
	for _, snap := range snaps {
		id := strings.ToLower(snap.fullID())
		short := strings.ToLower(snap.shortID())
		if id == lowerRef || short == lowerRef || strings.HasPrefix(id, lowerRef) {
			matched = append(matched, snap)
		}
	}
	if len(matched) == 0 {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: fmt.Sprintf("snapshot %q was not found in this destination", snapRef)}
	}
	if len(matched) > 1 {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: fmt.Sprintf("snapshot id prefix %q matches more than one snapshot", snapRef)}
	}
	snap := matched[0]
	kind, stackName, customPath, backupName := snap.classifyTags()
	if kind == "" {
		return runfile.BrowseResult{Status: runfile.StatusNotFound, Error: fmt.Sprintf("snapshot %q is not a homelab-ngx stack, server or path snapshot", snapRef)}
	}

	sz, files := snap.sizeAndFiles()
	detail := &runfile.BrowseSnapshotDetail{
		ID:         snap.fullID(),
		ShortID:    snap.shortID(),
		Kind:       kind,
		Time:       snap.Time.UTC(),
		Backup:     backupName,
		ServerID:   snap.Hostname,
		ServerName: snap.Hostname,
		Size:       sz,
		Files:      files,
	}

	switch kind {
	case runfile.BrowseKindStack:
		detail.Stack = stackName
		detail.Label = stackName
		var meta browseStackMeta
		if t.dumpJSON(ctx, detail.ID, runfile.MetaStackFile, &meta) {
			detail.Format = meta.Format
			detail.NewerFormat = meta.Format > browseStackMaxFormat
			detail.CoreVersion = meta.CoreVersion
			if meta.ServerName != "" {
				detail.ServerName = meta.ServerName
			}
			if meta.ServerID != "" {
				detail.ServerID = meta.ServerID
			}
			if meta.Label != "" {
				detail.Label = meta.Label
			}
			detail.Source = meta.Source
			detail.Commit = meta.Commit
			detail.Nixpkgs = meta.Nixpkgs
			detail.NixpkgsRev = meta.NixpkgsRev
			detail.MinVersion = meta.MinVersion
			detail.SkippedFolders = meta.SkippedFolders
			for _, f := range meta.Folders {
				sp := f.SnapshotPath
				if sp == "" && f.Key != "" {
					sp = "/" + path.Join("stack", strings.TrimPrefix(f.Key, "/"))
				}
				detail.Folders = append(detail.Folders, runfile.BrowseSnapshotFolder{
					Key:           f.Key,
					Label:         firstNonEmpty(f.Label, f.Key),
					Kind:          f.Kind,
					HostPath:      f.HostPath,
					Variable:      f.Variable,
					ContainerPath: f.ContainerPath,
					SnapshotPath:  sp,
				})
			}
		}
		sizes, counts, totalSz, totalFiles, lerr := t.sumStackFolders(ctx, detail.ID)
		if lerr != nil {
			return runfile.BrowseResult{Status: lerr.status, Error: lerr.msg}
		}
		seen := map[string]bool{}
		for i := range detail.Folders {
			k := detail.Folders[i].Key
			seen[k] = true
			detail.Folders[i].Size = sizes[k]
			detail.Folders[i].Files = counts[k]
		}
		// Include any /stack/<key> directories present in the snapshot even if
		// stack.json was missing or from a newer format.
		var extraKeys []string
		for k := range sizes {
			if !seen[k] {
				extraKeys = append(extraKeys, k)
			}
		}
		sort.Strings(extraKeys)
		for _, k := range extraKeys {
			detail.Folders = append(detail.Folders, runfile.BrowseSnapshotFolder{
				Key:          k,
				Label:        k,
				SnapshotPath: "/stack/" + k,
				Size:         sizes[k],
				Files:        counts[k],
			})
		}
		if detail.Size == 0 && totalSz > 0 {
			detail.Size = totalSz
		}
		if detail.Files == 0 && totalFiles > 0 {
			detail.Files = totalFiles
		}

	case runfile.BrowseKindServer:
		var meta browseServerMeta
		if t.dumpJSON(ctx, detail.ID, runfile.MetaServerFile, &meta) {
			detail.Format = meta.Format
			detail.NewerFormat = meta.Format > browseServerMaxFormat
			detail.CoreVersion = meta.CoreVersion
			if meta.ServerName != "" {
				detail.ServerName = meta.ServerName
			}
			if meta.ServerID != "" {
				detail.ServerID = meta.ServerID
			}
			detail.Sections = []runfile.BrowseServerSection{
				{Kind: "backups", Count: len(meta.Backups.Jobs)},
				{Kind: "notifications", Count: len(meta.Notifications)},
				{Kind: "host_settings", Count: len(meta.HostSettings)},
				{Kind: "arrays", Count: len(meta.Arrays)},
				{Kind: "ssh_keys", Count: len(meta.SSHKeys.Keys)},
			}
		}

	case runfile.BrowseKindPath:
		detail.Path = customPath
		if detail.Size == 0 && detail.Files == 0 {
			totalSz, totalFiles, lerr := t.sumAllFiles(ctx, detail.ID)
			if lerr != nil {
				return runfile.BrowseResult{Status: lerr.status, Error: lerr.msg}
			}
			detail.Size = totalSz
			detail.Files = totalFiles
		}
	}

	return runfile.BrowseResult{Status: runfile.StatusOK, Snapshot: detail}
}

// sumStackFolders streams `restic ls --no-lock --json --recursive <snapID> /stack`
// and aggregates file sizes and counts per top-level folder under /stack/<key>.
func (t *resticTool) sumStackFolders(ctx context.Context, snapID string) (sizes, counts map[string]int64, totalSize, totalFiles int64, rerr *resticErr) {
	sizes = map[string]int64{}
	counts = map[string]int64{}
	rerr = t.streamLS(ctx, snapID, "/stack", true, lsTimeout, func(n resticLSNode) bool {
		rel, ok := strings.CutPrefix(n.Path, "/stack/")
		if !ok || rel == "" {
			return true
		}
		key, _, hasSlash := strings.Cut(rel, "/")
		if key == "" {
			return true
		}
		if !hasSlash && n.Type == "dir" {
			if _, exists := sizes[key]; !exists {
				sizes[key] = 0
				counts[key] = 0
			}
			return true
		}
		if n.Type == "file" {
			sizes[key] += n.Size
			counts[key]++
			totalSize += n.Size
			totalFiles++
		}
		return true
	})
	if rerr != nil {
		return nil, nil, 0, 0, rerr
	}
	return sizes, counts, totalSize, totalFiles, nil
}

func (t *resticTool) sumAllFiles(ctx context.Context, snapID string) (totalSize, totalFiles int64, rerr *resticErr) {
	rerr = t.streamLS(ctx, snapID, "", true, lsTimeout, func(n resticLSNode) bool {
		if n.Type == "file" {
			totalSize += n.Size
			totalFiles++
		}
		return true
	})
	if rerr != nil {
		return 0, 0, rerr
	}
	return totalSize, totalFiles, nil
}
