package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"filippo.io/age"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stackbackup"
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
		return fmt.Sprintf("Update this server to Live Extension %s or later first", e.CoreVersion)
	}
	return "Update this server first"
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

// stateTarget is the resolved location where a stack's state lives or would be
// created, used by both fresh and installed restore.
type stateTarget struct {
	dir          string
	onSystem     bool
	hadOld       bool
	missingArray string
	missingLabel string
	readOnly     bool
}

func (s *Service) resolveStateTarget(ctx context.Context, name string) stateTarget {
	loc := s.resolveState(ctx, name)
	switch loc.Status {
	case stateOK:
		return stateTarget{dir: loc.Path, onSystem: loc.OnSystem, hadOld: true}
	case stateUnavailable:
		return stateTarget{missingArray: loc.MountPath, missingLabel: loc.Array}
	case stateReadOnly:
		return stateTarget{missingArray: loc.MountPath, missingLabel: loc.Array, readOnly: true}
	}
	ad := s.appDataInfo(ctx)
	if ad.Path != "" {
		if !ad.Mounted {
			return stateTarget{missingArray: ad.MountPath, missingLabel: ad.PoolLabel}
		}
		if ad.ReadOnly {
			return stateTarget{missingArray: ad.MountPath, missingLabel: ad.PoolLabel, readOnly: true}
		}
		return stateTarget{dir: filepath.Join(ad.Path, name), onSystem: false}
	}
	return stateTarget{dir: filepath.Join(s.host.StateDir, name), onSystem: true}
}

// DefaultRestoreStateDir returns where stack name's state directory would live
// on this host: an existing state directory if lookup finds one, else under the
// configured app-data array, else under host.StateDir (/var). When the app-data
// array is configured but unmounted, missingArray names its mountpoint.
func (s *Service) DefaultRestoreStateDir(ctx context.Context, name string) (dir, missingArray string, err error) {
	t := s.resolveStateTarget(ctx, name)
	if t.readOnly {
		return "", t.missingArray, storageReadOnly(name, t.missingLabel)
	}
	if t.missingArray != "" {
		return "", t.missingArray, nil
	}
	return t.dir, "", nil
}

// CheckRestoreManifest checks that a manifest from a backup snapshot can be
// read by this core (D17). A manifest major above ManifestMajor or a newer 1.x
// minor that fails this host's rules returns *UpdateRequiredError.
func (s *Service) CheckRestoreManifest(rawManifest json.RawMessage, minVersion, coreVersion string) error {
	ver, err := peekManifestVersion(rawManifest)
	if err == nil && ver.isStr && ver.major > ManifestMajor {
		return &UpdateRequiredError{
			CoreVersion: coreVersion,
			Reason:      fmt.Sprintf("manifest version %q requires a newer Live Extension", ver.raw),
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

// buildRestoredVarsFile converts snapshot variables, added folders and egress
// rules into the encrypted variables.age shape, applying optional path-variable
// overrides.
func buildRestoredVarsFile(now int64, vars []stackbackup.Var, folders []stackbackup.AddedFolder, egress []stackbackup.Egress, pathOverrides map[string]string) varsFile {
	vf := varsFile{
		Version:   varsFormat,
		Variables: make([]storedVar, 0, len(vars)),
		Folders:   make([]storedFolder, 0, len(folders)),
		Egress:    make([]storedEgress, 0, len(egress)),
	}
	seenVar := map[string]bool{}
	for _, v := range vars {
		ts := v.UpdatedAt
		if ts == 0 {
			ts = now
		}
		val := v.Value
		if ov, ok := pathOverrides[v.Name]; ok && ov != "" {
			val = ov
		}
		seenVar[v.Name] = true
		vf.Variables = append(vf.Variables, storedVar{
			Name:      v.Name,
			Value:     val,
			Secret:    v.Secret,
			ReadOnly:  v.ReadOnly,
			UpdatedAt: ts,
		})
	}
	for k, ov := range pathOverrides {
		if ov != "" && !seenVar[k] {
			vf.Variables = append(vf.Variables, storedVar{
				Name:      k,
				Value:     ov,
				UpdatedAt: now,
			})
		}
	}
	for _, af := range folders {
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
	for _, eg := range egress {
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
	return vf
}

type restoredStackSpec struct {
	name           string
	source         string
	rev            string
	url            string
	manifest       json.RawMessage
	minVersion     string
	coreVersion    string
	checkFormat    bool
	subnet         string
	autostart      bool
	label          string
	quietUpdates   string
	maskedUnits    []string
	declinedGrants []string
	nixpkgs        string
	nixpkgsRev     string
	sshKey         string
	oldIDs         []age.Identity
	variables      []stackbackup.Var
	addedFolders   []stackbackup.AddedFolder
	egress         []stackbackup.Egress
}

// registerRestoredStack validates and registers one uninstalled stack from
// either stacks.lock.json (restoreOne) or a restic backup (InstallFromBackup).
func (s *Service) registerRestoredStack(ctx context.Context, in restoredStackSpec) (bool, error) {
	if !ValidName(in.name) {
		return false, fmt.Errorf("%q is not a stack name", in.name)
	}
	if in.rev == "" || in.url == "" || in.source == "" {
		return false, errors.New("source, rev and url are required")
	}
	if in.checkFormat {
		if err := s.CheckRestoreManifest(in.manifest, in.minVersion, in.coreVersion); err != nil {
			return false, err
		}
	}
	m, err := s.readStored(string(in.manifest), in.minVersion)
	if err != nil {
		return false, fmt.Errorf("manifest: %w", err)
	}
	if err := hostUnitsClash(in.name, m); err != nil {
		return false, err
	}
	label, err := validLabel(in.label)
	if err != nil {
		return false, err
	}
	if in.nixpkgs != "" && !ValidNixpkgs(in.nixpkgs) {
		return false, fmt.Errorf("nixpkgs %q is not a nixpkgs choice for this manifest", in.nixpkgs)
	}
	if in.nixpkgsRev != "" && !commitRE.MatchString(in.nixpkgsRev) {
		return false, fmt.Errorf("nixpkgs_rev %q is not a nixpkgs commit for this manifest", in.nixpkgsRev)
	}
	if _, err := s.st.Queries().GetStack(ctx, in.name); err == nil {
		return false, httpx.Conflict("stack_exists", "stack %q is already installed", in.name)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err := s.ifaceFree(ctx, in.name); err != nil {
		return false, err
	}
	disabled, declined, eff := restoreEnabled(m, in.maskedUnits, in.declinedGrants)
	if err := s.grantClash(ctx, in.name, eff.GrantEntries()); err != nil {
		return false, err
	}
	if _, err := s.createStateDir(ctx, in.name); err != nil {
		return false, err
	}

	var resealed bool
	if len(in.oldIDs) > 0 {
		resealed, err = s.resealVarsFile(in.name, in.oldIDs)
		if err != nil {
			return false, err
		}
	} else if len(in.variables) > 0 || len(in.addedFolders) > 0 || len(in.egress) > 0 {
		vf := buildRestoredVarsFile(s.now().UnixMilli(), in.variables, in.addedFolders, in.egress, nil)
		s.varsMu.Lock()
		saveErr := s.saveVarsFile(in.name, vf)
		s.varsMu.Unlock()
		if saveErr != nil {
			return false, fmt.Errorf("sealing variables for %s: %w", in.name, saveErr)
		}
	}

	subnet := in.subnet
	if _, _, err := addrs(subnet); err != nil {
		subnet = ""
	}
	autostart := int64(0)
	if in.autostart {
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
			Name:           in.name,
			Source:         in.source,
			Now:            s.now().UnixMilli(),
			Rev:            in.rev,
			Url:            in.url,
			Manifest:       encode(m),
			MinVersion:     lockMinVersion(in.minVersion),
			WantRunning:    0,
			Autostart:      autostart,
			Subnet:         subnet,
			Label:          label,
			NixpkgsRev:     in.nixpkgsRev,
			Nixpkgs:        in.nixpkgs,
			MaskedUnits:    encodeMasks(disabled),
			DeclinedGrants: encodeDeclined(declined),
			SshKey:         in.sshKey,
			QuietUpdates:   quietLocked(in.quietUpdates),
		})
	})
	if err != nil {
		return false, err
	}
	s.syncAPITokenLogged(ctx, in.name)
	s.materializePathsLogged(in.name, eff)
	s.syncStackRoutesLogged(ctx, in.name)
	s.CheckStateProblems(ctx)
	return resealed, nil
}

// InstallFromBackup registers an uninstalled stack at its backed-up commit and
// nixpkgs rev, sealing its plain-text variables, added folders and egress to
// this host's age key. Data should already be extracted before calling this
// and starting the stack (D12).
func (s *Service) InstallFromBackup(ctx context.Context, in stackbackup.RestoreInput) error {
	if _, err := s.registerRestoredStack(ctx, restoredStackSpec{
		name:           in.Name,
		source:         in.Source,
		rev:            in.Commit,
		url:            in.URL,
		manifest:       in.Manifest,
		minVersion:     in.MinVersion,
		coreVersion:    in.CoreVersion,
		checkFormat:    true,
		subnet:         in.Subnet,
		autostart:      in.Autostart,
		label:          in.Label,
		quietUpdates:   in.QuietUpdates,
		maskedUnits:    in.MaskedUnits,
		declinedGrants: in.DeclinedGrants,
		nixpkgs:        in.Nixpkgs,
		nixpkgsRev:     in.NixpkgsRev,
		sshKey:         in.SSHKey,
		variables:      in.Variables,
		addedFolders:   in.AddedFolders,
		egress:         in.Egress,
	}); err != nil {
		return err
	}
	s.writeLock(ctx)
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
	o, err := s.begin(ctx, name, opStart)
	if err != nil {
		return err
	}
	err = s.start(ctx, o, name)
	s.finish(name, o, err)
	return err
}

// RestoreLinks adds backed-up links whose endpoints are both currently
// installed and reloads affected firewalls and hosts files live.
func (s *Service) RestoreLinks(ctx context.Context, links []stackbackup.Link) error {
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
