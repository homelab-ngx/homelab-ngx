package backups

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/store"
)

// browseTimeout bounds one read-only repository browse operation.
const browseTimeout = 2 * time.Minute

var browseSeq atomic.Int64

// BrowseNotFoundError means a requested server, stack or snapshot does not
// exist in the restic repository.
type BrowseNotFoundError struct {
	Code string
	Msg  string
}

func (e *BrowseNotFoundError) Error() string { return e.Msg }

// BrowseUnreachableError means the restic repository could not be reached or
// read during a browse request.
type BrowseUnreachableError struct {
	Msg string
}

func (e *BrowseUnreachableError) Error() string { return e.Msg }

func validBrowseSnapshotID(id string) bool {
	if len(id) < 6 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func (s *Service) runBrowse(ctx context.Context, id int64, bs runfile.BrowseSpec, notFoundCode string) (store.BackupDestination, runfile.BrowseResult, error) {
	row, err := s.destination(ctx, id)
	if err != nil {
		return store.BackupDestination{}, runfile.BrowseResult{}, err
	}
	if row.Kind != string(KindRestic) {
		return store.BackupDestination{}, runfile.BrowseResult{}, invalid("invalid_destination", "only a restic destination can be browsed")
	}
	d, _, err := s.destinationSpec(row)
	if err != nil {
		return store.BackupDestination{}, runfile.BrowseResult{}, &BrowseUnreachableError{Msg: err.Error()}
	}

	seq := browseSeq.Add(1)
	dir := filepath.Join(s.cfg.RunDir, fmt.Sprintf("browse-%d-%d-%d", id, s.now().UnixNano(), seq))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return store.BackupDestination{}, runfile.BrowseResult{}, err
	}
	defer os.RemoveAll(dir)

	spec := &runfile.Spec{
		Version:      runfile.Version,
		Backup:       "browse",
		WorkDir:      dir,
		CacheDir:     s.cfg.CacheDir,
		Browse:       &bs,
		Destinations: []runfile.Destination{d},
	}
	specPath, statePath := filepath.Join(dir, "spec.json"), filepath.Join(dir, "state.json")
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		return store.BackupDestination{}, runfile.BrowseResult{}, err
	}

	bctx, cancel := context.WithTimeout(ctx, browseTimeout)
	defer cancel()
	unit := fmt.Sprintf("homelab-backup-browse-%d-%d", id, seq)
	// Pass write=nil so the sandbox grants no write access even to local repos.
	_, runErr := s.launch(bctx, unit, "Homelab backup browse: "+row.Name, specPath, statePath, nil, nil, true, "--browse")
	st, err := runfile.ReadState(statePath)
	if err != nil {
		msg := "the browse left no result"
		if runErr != nil {
			msg = "the browse could not run: " + runErr.Error()
		}
		return store.BackupDestination{}, runfile.BrowseResult{}, &BrowseUnreachableError{Msg: msg}
	}
	if st.Browse == nil {
		msg := st.Error
		if msg == "" {
			msg = "the browse left no result"
		}
		return store.BackupDestination{}, runfile.BrowseResult{}, &BrowseUnreachableError{Msg: msg}
	}
	res := *st.Browse
	if res.Status != runfile.BrowseStatusOK {
		return store.BackupDestination{}, res, browseStatusError(res, notFoundCode)
	}
	return row, res, nil
}

func browseStatusError(res runfile.BrowseResult, notFoundCode string) error {
	msg := res.Error
	if msg == "" {
		msg = "could not read the backup repository"
	}
	switch res.Status {
	case runfile.BrowseStatusNotFound:
		if notFoundCode == "" {
			notFoundCode = "not_found"
		}
		return &BrowseNotFoundError{Code: notFoundCode, Msg: msg}
	case runfile.BrowseStatusRepoNotFound:
		return invalid("repository_not_found", "%s", msg)
	case runfile.BrowseStatusWrongPass:
		return invalid("wrong_password", "%s", msg)
	case runfile.BrowseStatusOldFormat:
		return invalid("unsupported_repository_format", "%s", msg)
	default:
		return &BrowseUnreachableError{Msg: msg}
	}
}

func mapBrowseSnapshots(in []runfile.BrowseSnapshot) []BrowseSnapshot {
	out := make([]BrowseSnapshot, 0, len(in))
	for _, sn := range in {
		out = append(out, BrowseSnapshot{
			Id:      sn.ID,
			ShortId: sn.ShortID,
			Time:    sn.Time.UTC(),
			Backup:  sn.Backup,
			Size:    sn.Size,
			Files:   sn.Files,
		})
	}
	return out
}

// BrowseDestination reads a restic destination through the runner sandbox and
// lists the servers that have homelab-ngx snapshots in it.
func (s *Service) BrowseDestination(ctx context.Context, id int64) (DestinationBrowse, error) {
	row, res, err := s.runBrowse(ctx, id, runfile.BrowseSpec{Mode: runfile.BrowseModeServers}, "")
	if err != nil {
		return DestinationBrowse{}, err
	}
	servers := make([]BrowseServer, 0, len(res.Servers))
	for _, srv := range res.Servers {
		servers = append(servers, BrowseServer{
			ServerId:        srv.ServerID,
			ServerName:      srv.ServerName,
			CoreVersion:     srv.CoreVersion,
			LastBackup:      srv.LastBackup.UTC(),
			StackCount:      srv.StackCount,
			PathCount:       srv.PathCount,
			ServerSnapshots: srv.ServerSnapshots,
			TotalSnapshots:  srv.TotalSnapshots,
		})
	}
	return DestinationBrowse{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		Servers:         servers,
	}, nil
}

// BrowseServer lists one server's stacks, server settings snapshots and custom
// paths in a restic destination.
func (s *Service) BrowseServer(ctx context.Context, id int64, serverID string) (BrowseServerDetail, error) {
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return BrowseServerDetail{}, invalid("invalid_server", "server id is required")
	}
	row, res, err := s.runBrowse(ctx, id, runfile.BrowseSpec{
		Mode:     runfile.BrowseModeServer,
		ServerID: serverID,
	}, "unknown_server")
	if err != nil {
		return BrowseServerDetail{}, err
	}
	if res.Server == nil {
		return BrowseServerDetail{}, &BrowseUnreachableError{Msg: "the browse returned no server detail"}
	}
	srv := res.Server
	stacks := make([]BrowseStack, 0, len(srv.Stacks))
	for _, sk := range srv.Stacks {
		stacks = append(stacks, BrowseStack{
			Stack:            sk.Stack,
			Label:            sk.Label,
			Commit:           sk.Commit,
			CoreVersion:      sk.CoreVersion,
			Nixpkgs:          sk.Nixpkgs,
			NixpkgsRev:       sk.NixpkgsRev,
			LastBackup:       sk.LastBackup.UTC(),
			Size:             sk.Size,
			SnapshotCount:    sk.SnapshotCount,
			LatestSnapshotId: sk.LatestSnapshotID,
			NewerFormat:      sk.NewerFormat,
		})
	}
	paths := make([]BrowseCustomPath, 0, len(srv.Paths))
	for _, p := range srv.Paths {
		paths = append(paths, BrowseCustomPath{
			Path:             p.Path,
			LastBackup:       p.LastBackup.UTC(),
			Size:             p.Size,
			SnapshotCount:    p.SnapshotCount,
			LatestSnapshotId: p.LatestSnapshotID,
			Snapshots:        mapBrowseSnapshots(p.Snapshots),
		})
	}
	return BrowseServerDetail{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		ServerId:        srv.ServerID,
		ServerName:      srv.ServerName,
		CoreVersion:     srv.CoreVersion,
		LastBackup:      srv.LastBackup.UTC(),
		Stacks:          stacks,
		ServerSnapshots: mapBrowseSnapshots(srv.ServerSnapshots),
		Paths:           paths,
	}, nil
}

// BrowseStack lists one stack's snapshots by date (newest first) on a server in
// a restic destination.
func (s *Service) BrowseStack(ctx context.Context, id int64, serverID, stackName string) (BrowseStackDetail, error) {
	serverID = strings.TrimSpace(serverID)
	stackName = strings.TrimSpace(stackName)
	if serverID == "" {
		return BrowseStackDetail{}, invalid("invalid_server", "server id is required")
	}
	if stackName == "" {
		return BrowseStackDetail{}, invalid("invalid_stack", "stack name is required")
	}
	row, res, err := s.runBrowse(ctx, id, runfile.BrowseSpec{
		Mode:     runfile.BrowseModeStack,
		ServerID: serverID,
		Stack:    stackName,
	}, "unknown_stack")
	if err != nil {
		return BrowseStackDetail{}, err
	}
	if res.Stack == nil {
		return BrowseStackDetail{}, &BrowseUnreachableError{Msg: "the browse returned no stack detail"}
	}
	sk := res.Stack
	return BrowseStackDetail{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		ServerId:        sk.ServerID,
		ServerName:      sk.ServerName,
		Stack:           sk.Stack,
		Label:           sk.Label,
		Snapshots:       mapBrowseSnapshots(sk.Snapshots),
	}, nil
}

// BrowseSnapshot reads one homelab-ngx snapshot's non-secret metadata and, for
// a stack snapshot, its folders with sizes.
func (s *Service) BrowseSnapshot(ctx context.Context, id int64, snapshotID string) (BrowseSnapshotDetail, error) {
	snapshotID = strings.TrimSpace(snapshotID)
	if !validBrowseSnapshotID(snapshotID) {
		return BrowseSnapshotDetail{}, invalid("invalid_snapshot", "snapshot id must be 6 to 64 hexadecimal characters")
	}
	row, res, err := s.runBrowse(ctx, id, runfile.BrowseSpec{
		Mode:     runfile.BrowseModeSnapshot,
		Snapshot: snapshotID,
	}, "unknown_snapshot")
	if err != nil {
		return BrowseSnapshotDetail{}, err
	}
	if res.Snapshot == nil {
		return BrowseSnapshotDetail{}, &BrowseUnreachableError{Msg: "the browse returned no snapshot detail"}
	}
	sn := res.Snapshot
	skipped := sn.SkippedFolders
	if skipped == nil {
		skipped = []string{}
	}
	folders := make([]BrowseSnapshotFolder, 0, len(sn.Folders))
	for _, f := range sn.Folders {
		folders = append(folders, BrowseSnapshotFolder{
			Key:           f.Key,
			Label:         f.Label,
			Kind:          f.Kind,
			HostPath:      f.HostPath,
			Variable:      f.Variable,
			ContainerPath: f.ContainerPath,
			SnapshotPath:  f.SnapshotPath,
			Size:          f.Size,
			Files:         f.Files,
		})
	}
	sections := make([]BrowseServerSection, 0, len(sn.Sections))
	for _, sec := range sn.Sections {
		sections = append(sections, BrowseServerSection{
			Kind:  BrowseServerSectionKind(sec.Kind),
			Count: sec.Count,
		})
	}
	return BrowseSnapshotDetail{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		Id:              sn.ID,
		ShortId:         sn.ShortID,
		Kind:            BrowseSnapshotKind(sn.Kind),
		Time:            sn.Time.UTC(),
		Backup:          sn.Backup,
		ServerId:        sn.ServerID,
		ServerName:      sn.ServerName,
		CoreVersion:     sn.CoreVersion,
		Format:          sn.Format,
		NewerFormat:     sn.NewerFormat,
		Size:            sn.Size,
		Files:           sn.Files,
		Stack:           sn.Stack,
		Label:           sn.Label,
		Source:          sn.Source,
		Commit:          sn.Commit,
		Nixpkgs:         sn.Nixpkgs,
		NixpkgsRev:      sn.NixpkgsRev,
		MinVersion:      sn.MinVersion,
		SkippedFolders:  skipped,
		Folders:         folders,
		Sections:        sections,
		Path:            sn.Path,
	}, nil
}
