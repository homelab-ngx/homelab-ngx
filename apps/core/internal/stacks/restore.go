package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// UpdateRequiredError reports a backup snapshot whose manifest major or minimum
// version is newer than this core can read (D17).
type UpdateRequiredError struct {
	CoreVersion string
	Reason      string
}

func (e *UpdateRequiredError) Error() string {
	if e.CoreVersion != "" {
		return fmt.Sprintf("Update this server to core %s or later first", e.CoreVersion)
	}
	return "Update this server first"
}

// RestoreStackInput holds everything needed to install an uninstalled stack
// from a backup's /homelab/stack.json before its first start (D12).
type RestoreStackInput struct {
	Name           string
	Source         string
	URL            string
	Commit         string
	Manifest       json.RawMessage
	MinVersion     string
	CoreVersion    string
	Subnet         string
	Autostart      bool
	WantRunning    bool
	Label          string
	QuietUpdates   string
	MaskedUnits    []string
	DeclinedGrants []string
	Nixpkgs        string
	NixpkgsRev     string
	SSHKey         string
	Variables      []BackupStackVar
	AddedFolders   []BackupStackAddedFolder
	Egress         []BackupStackEgress
}

// IsInstalled reports whether a stack named name is currently installed.
func (s *Service) IsInstalled(ctx context.Context, name string) (bool, error) {
	_, err := s.st.Queries().GetStack(ctx, name)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, err
}

// DefaultRestoreStateDir returns where stack name's state directory would live
// on this host: an existing state directory if lookup finds one, else under the
// configured app-data array, else under host.StateDir (/var). When the app-data
// array is configured but unmounted, missingArray names its mountpoint.
func (s *Service) DefaultRestoreStateDir(ctx context.Context, name string) (dir, missingArray string, err error) {
	loc := s.resolveState(ctx, name)
	switch loc.Status {
	case stateOK:
		return loc.Path, "", nil
	case stateUnavailable:
		return "", loc.MountPath, nil
	case stateReadOnly:
		return "", loc.MountPath, storageReadOnly(name, loc.Array)
	}
	ad := s.appDataInfo(ctx)
	if ad.Path != "" {
		if !ad.Mounted {
			return "", ad.MountPath, nil
		}
		if ad.ReadOnly {
			return "", ad.MountPath, storageReadOnly(name, ad.PoolLabel)
		}
		return filepath.Join(ad.Path, name), "", nil
	}
	return filepath.Join(s.host.StateDir, name), "", nil
}

// CheckRestoreManifest checks that a manifest from a backup snapshot can be
// read by this core (D17). A manifest major above ManifestMajor or a newer 1.x
// minor that fails this host's rules returns *UpdateRequiredError.
func (s *Service) CheckRestoreManifest(rawManifest json.RawMessage, minVersion, coreVersion string) error {
	ver, err := peekManifestVersion(rawManifest)
	if err == nil && ver.isStr && ver.major > ManifestMajor {
		return &UpdateRequiredError{
			CoreVersion: coreVersion,
			Reason:      fmt.Sprintf("manifest version %q requires a newer core", ver.raw),
		}
	}
	_, err = s.readStored(string(rawManifest), minVersion)
	if err != nil {
		if code, ok := invalidCode(err); ok && code == CodeManifestTooNew {
			return &UpdateRequiredError{
				CoreVersion: coreVersion,
				Reason:      err.Error(),
			}
		}
		return fmt.Errorf("manifest: %w", err)
	}
	return nil
}

// PrepareRestoreStateDir ensures stack name's state directory exists before
// data extraction runs, and scaffolds the minimal nspawn OS tree inside root/
// when root/ does not exist yet so restoring state folders into root/ still
// lets the container boot cleanly. created reports whether this call created
// the state directory.
func (s *Service) PrepareRestoreStateDir(ctx context.Context, name string) (path string, created bool, err error) {
	if !ValidName(name) {
		return "", false, fmt.Errorf("%q is not a stack name", name)
	}
	loc := s.resolveState(ctx, name)
	if loc.Status == stateOK {
		if !exists(filepath.Join(loc.Path, "root")) {
			if err := scaffoldContainerRoot(loc.Path); err != nil {
				return "", false, err
			}
		}
		return loc.Path, false, nil
	}
	p, err := s.createStateDir(ctx, name)
	if err != nil {
		return "", false, err
	}
	if !exists(filepath.Join(p, "root")) {
		if err := scaffoldContainerRoot(p); err != nil {
			return "", true, err
		}
	}
	return p, true, nil
}

// InstallFromBackup registers an uninstalled stack at its backed-up commit and
// nixpkgs rev, sealing its plain-text variables, added folders and egress to
// this host's age key. Data should already be extracted before calling this
// and starting the stack (D12).
func (s *Service) InstallFromBackup(ctx context.Context, in RestoreStackInput) error {
	if !ValidName(in.Name) {
		return fmt.Errorf("%q is not a stack name", in.Name)
	}
	if in.Commit == "" || in.URL == "" || in.Source == "" {
		return errors.New("source, commit and url are required")
	}
	if err := s.CheckRestoreManifest(in.Manifest, in.MinVersion, in.CoreVersion); err != nil {
		return err
	}
	m, err := s.readStored(string(in.Manifest), in.MinVersion)
	if err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if err := hostUnitsClash(in.Name, m); err != nil {
		return err
	}
	label, err := validLabel(in.Label)
	if err != nil {
		return err
	}
	if in.Nixpkgs != "" && !ValidNixpkgs(in.Nixpkgs) {
		return fmt.Errorf("nixpkgs %q is not a nixpkgs choice for this manifest", in.Nixpkgs)
	}
	if in.NixpkgsRev != "" && !commitRE.MatchString(in.NixpkgsRev) {
		return fmt.Errorf("nixpkgs_rev %q is not a nixpkgs commit for this manifest", in.NixpkgsRev)
	}
	if _, err := s.st.Queries().GetStack(ctx, in.Name); err == nil {
		return httpx.Conflict("stack_exists", "stack %q is already installed", in.Name)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := s.ifaceFree(ctx, in.Name); err != nil {
		return err
	}
	disabled, declined, eff := restoreEnabled(m, in.MaskedUnits, in.DeclinedGrants)
	if err := s.grantClash(ctx, in.Name, eff.GrantEntries()); err != nil {
		return err
	}
	if _, err := s.createStateDir(ctx, in.Name); err != nil {
		return err
	}

	// Seal plain-text variables, added folders and egress to this host's age key.
	if len(in.Variables) > 0 || len(in.AddedFolders) > 0 || len(in.Egress) > 0 {
		vf := varsFile{
			Version:   varsFormat,
			Variables: make([]storedVar, 0, len(in.Variables)),
			Folders:   make([]storedFolder, 0, len(in.AddedFolders)),
			Egress:    make([]storedEgress, 0, len(in.Egress)),
		}
		now := s.now().UnixMilli()
		for _, v := range in.Variables {
			ts := v.UpdatedAt
			if ts == 0 {
				ts = now
			}
			vf.Variables = append(vf.Variables, storedVar{
				Name:      v.Name,
				Value:     v.Value,
				Secret:    v.Secret,
				ReadOnly:  v.ReadOnly,
				UpdatedAt: ts,
			})
		}
		for _, af := range in.AddedFolders {
			ts := af.UpdatedAt
			if ts == 0 {
				ts = now
			}
			vf.Folders = append(vf.Folders, storedFolder{
				Host:      af.Host,
				Mount:     af.Mount,
				ReadOnly:  af.ReadOnly,
				UpdatedAt: ts,
			})
		}
		for _, eg := range in.Egress {
			ts := eg.UpdatedAt
			if ts == 0 {
				ts = now
			}
			vf.Egress = append(vf.Egress, storedEgress{
				To:        eg.To,
				Port:      eg.Port,
				PortEnd:   eg.PortEnd,
				Proto:     eg.Proto,
				UpdatedAt: ts,
			})
		}
		s.varsMu.Lock()
		saveErr := s.saveVarsFile(in.Name, vf)
		s.varsMu.Unlock()
		if saveErr != nil {
			return fmt.Errorf("sealing variables for %s: %w", in.Name, saveErr)
		}
	}

	subnet := in.Subnet
	if _, _, err := addrs(subnet); err != nil {
		subnet = ""
	}
	autostart := int64(0)
	if in.Autostart {
		autostart = 1
	}
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		rows, err := q.ListStacks(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if subnet != "" && r.Subnet == subnet {
				subnet = ""
			}
		}
		return q.RestoreStack(ctx, store.RestoreStackParams{
			Name:           in.Name,
			Source:         in.Source,
			Now:            s.now().UnixMilli(),
			Rev:            in.Commit,
			Url:            in.URL,
			Manifest:       encode(m),
			MinVersion:     lockMinVersion(in.MinVersion),
			WantRunning:    0,
			Autostart:      autostart,
			Subnet:         subnet,
			Label:          label,
			NixpkgsRev:     in.NixpkgsRev,
			Nixpkgs:        in.Nixpkgs,
			MaskedUnits:    encodeMasks(disabled),
			DeclinedGrants: encodeDeclined(declined),
			SshKey:         in.SSHKey,
			QuietUpdates:   quietLocked(in.QuietUpdates),
		})
	})
	if err != nil {
		return err
	}
	s.syncAPITokenLogged(ctx, in.Name)
	s.materializePathsLogged(in.Name, eff)
	s.writeLock(ctx)
	s.CheckStateProblems(ctx)
	s.log.Info("stack installed from backup", "stack", in.Name, "rev", in.Commit, "nixpkgs_rev", in.NixpkgsRev)
	return nil
}

// StartAndWait builds (if needed), starts, and waits for stack name to become
// healthy synchronously. Cancelling ctx cancels the build/health wait.
func (s *Service) StartAndWait(ctx context.Context, name string) error {
	r, err := s.row(ctx, name)
	if err != nil {
		return err
	}
	if err := s.startCheck(ctx, name)(r); err != nil {
		return err
	}
	o, err := s.begin(name, opStart)
	if err != nil {
		return err
	}
	err = s.start(ctx, o, name)
	s.finish(name, o, err)
	return err
}

// RestoreLinks adds backed-up links whose endpoints are both currently
// installed and reloads affected firewalls and hosts files live.
func (s *Service) RestoreLinks(ctx context.Context, links []BackupStackLink) error {
	if len(links) == 0 {
		return nil
	}
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return err
	}
	installed := make(map[string]bool, len(rows))
	for _, r := range rows {
		installed[r.Name] = true
	}
	var added []linkRecord
	now := s.now().UnixMilli()
	err = func() error {
		s.linksMu.Lock()
		defer s.linksMu.Unlock()
		recs, err := s.loadLinkRecordsLocked(ctx)
		if err != nil {
			return err
		}
		for _, l := range links {
			if l.From == "" || l.To == "" || l.From == l.To {
				continue
			}
			if !installed[l.From] || !installed[l.To] {
				continue
			}
			ts := l.UpdatedAt
			if ts == 0 {
				ts = now
			}
			lr := canonicalLink(linkRecord{From: l.From, To: l.To, TwoWay: l.TwoWay, UpdatedAt: ts})
			recs = mergeLinkRecord(recs, lr)
			added = append(added, lr)
		}
		if len(added) == 0 {
			return nil
		}
		return s.saveLinkRecordsLocked(recs)
	}()
	if err != nil {
		return err
	}
	for _, lr := range added {
		if err := s.applyLinkPairChanges(ctx, lr.From, lr.To); err != nil {
			s.log.Warn("restored stack link could not be applied live", "from", lr.From, "to", lr.To, "error", err)
		}
	}
	return nil
}
