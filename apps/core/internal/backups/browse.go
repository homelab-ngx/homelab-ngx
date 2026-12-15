package backups

import (
	"context"
	"strings"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/store"
)

// browseTimeout bounds one read-only repository browse operation.
const browseTimeout = 2 * time.Minute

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

	// Pass write=nil so the sandbox grants no write access even to local repos.
	out, err := s.runShort(ctx, shortRun{
		kind: "browse", desc: "Homelab backup browse: " + row.Name, dest: d,
		spec: runfile.Spec{Mode: runfile.ModeBrowse, Browse: &bs}, timeout: browseTimeout,
	})
	if err != nil {
		return store.BackupDestination{}, runfile.BrowseResult{}, err
	}
	if out.readErr != nil {
		msg := "the browse left no result"
		if out.runErr != nil {
			msg = "the browse could not run: " + out.runErr.Error()
		}
		return store.BackupDestination{}, runfile.BrowseResult{}, &BrowseUnreachableError{Msg: msg}
	}
	st := out.state
	if st.Browse == nil {
		msg := st.Error
		if msg == "" {
			msg = "the browse left no result"
		}
		return store.BackupDestination{}, runfile.BrowseResult{}, &BrowseUnreachableError{Msg: msg}
	}
	res := *st.Browse
	if res.Status != runfile.StatusOK {
		if notFoundCode == "" {
			notFoundCode = "not_found"
		}
		return store.BackupDestination{}, res, resticStatusError(res.Status, res.Error, resticErrOpts{
			fallback:     "could not read the backup repository",
			notFoundCode: notFoundCode,
		})
	}
	return row, res, nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// BrowseDestination reads a restic destination through the runner sandbox and
// lists the servers that have homelab-ngx snapshots in it.
func (s *Service) BrowseDestination(ctx context.Context, id int64) (DestinationBrowse, error) {
	row, res, err := s.runBrowse(ctx, id, runfile.BrowseSpec{Mode: runfile.BrowseModeServers}, "")
	if err != nil {
		return DestinationBrowse{}, err
	}
	return DestinationBrowse{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		Servers:         nonNilSlice(res.Servers),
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
	paths := nonNilSlice(srv.Paths)
	for i := range paths {
		paths[i].Snapshots = nonNilSlice(paths[i].Snapshots)
	}
	return BrowseServerDetail{
		DestinationId:   row.ID,
		DestinationName: row.Name,
		ServerId:        srv.ServerID,
		ServerName:      srv.ServerName,
		CoreVersion:     srv.CoreVersion,
		LastBackup:      srv.LastBackup.UTC(),
		Stacks:          nonNilSlice(srv.Stacks),
		ServerSnapshots: nonNilSlice(srv.ServerSnapshots),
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
		Snapshots:       nonNilSlice(sk.Snapshots),
	}, nil
}

// BrowseSnapshot reads one homelab-ngx snapshot's non-secret metadata and, for
// a stack snapshot, its folders with sizes.
func (s *Service) BrowseSnapshot(ctx context.Context, id int64, snapshotID string) (BrowseSnapshotDetail, error) {
	snapshotID = strings.TrimSpace(snapshotID)
	if !runfile.ValidSnapshotID(snapshotID) {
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
		SkippedFolders:  nonNilSlice(sn.SkippedFolders),
		Folders:         nonNilSlice(sn.Folders),
		Sections:        sections,
		Path:            sn.Path,
	}, nil
}
