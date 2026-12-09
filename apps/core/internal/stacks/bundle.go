package stacks

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// BundleVersion is the format version of an encrypted stacks backup archive.
const BundleVersion = 1

// minPassphraseLength keeps exported stack secrets from using a trivial passphrase.
const minPassphraseLength = 8

// maxBundleUncompressed bounds the decompressed backup archive to guard against zip bombs.
const maxBundleUncompressed = 128 << 20

// maxBundleEntries bounds the number of entries extracted from a backup archive.
const maxBundleEntries = 20_000

type bundleManifest struct {
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	DraftsDir string    `json:"drafts_dir,omitempty"`
}

type bundleDraftMeta struct {
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	ForkedFrom string `json:"forked_from,omitempty"`
	ForkedRev  string `json:"forked_rev,omitempty"`
}

// ExportBackup builds a passphrase-encrypted tar.gz archive of the host's
// stack configuration: stacks.lock.json, decrypted per-stack variables (env,
// secrets, added folders, added egress), links.json, and local drafts (their
// git repos and metadata). App data folders are not included.
func (s *Service) ExportBackup(ctx context.Context, passphrase string) ([]byte, error) {
	if len(passphrase) < minPassphraseLength {
		return nil, httpx.Unprocessable("weak_passphrase", "passphrase must be at least %d characters", minPassphraseLength)
	}
	lock, err := s.CurrentLock(ctx)
	if err != nil {
		return nil, err
	}
	links, err := s.loadLinkRecords(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading stack links: %w", err)
	}

	// Collect decrypted variables for every installed stack that has a variables.age.
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	varsByStack := make(map[string][]byte)
	for _, r := range rows {
		vf, verr := s.loadStored(r.Name)
		if verr != nil {
			if agefile.IsWrongKey(verr) {
				return nil, httpx.Unprocessable("variables_locked", "stack %q variables are sealed to another host's key; unlock them before backing up", r.Name)
			}
			return nil, fmt.Errorf("reading variables for stack %q: %w", r.Name, verr)
		}
		if vf.Version == 0 {
			continue
		}
		raw, err := json.MarshalIndent(vf, "", "  ")
		if err != nil {
			return nil, err
		}
		varsByStack[r.Name] = append(raw, '\n')
	}

	// Collect drafts metadata.
	draftRows, err := s.st.Queries().ListDrafts(ctx)
	if err != nil {
		return nil, err
	}
	draftMeta := make([]bundleDraftMeta, 0, len(draftRows))
	for _, d := range draftRows {
		draftMeta = append(draftMeta, bundleDraftMeta{
			Name:       d.Name,
			CreatedAt:  d.CreatedAt,
			ForkedFrom: d.ForkedFrom,
			ForkedRev:  d.ForkedRev,
		})
	}

	now := s.now().UTC()
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	tw := tar.NewWriter(gz)

	writeEntry := func(name string, data []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{
			Name:    name,
			Mode:    mode,
			Size:    int64(len(data)),
			ModTime: now,
		}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	manifestBytes, err := json.MarshalIndent(bundleManifest{
		Version:   BundleVersion,
		CreatedAt: now,
		DraftsDir: s.host.DraftsDir,
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeEntry("manifest.json", append(manifestBytes, '\n'), 0o644); err != nil {
		return nil, err
	}

	lockBytes, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeEntry(LockFile, append(lockBytes, '\n'), 0o644); err != nil {
		return nil, err
	}

	if len(links) > 0 {
		linksBytes, err := json.MarshalIndent(linksFile{Version: LinksVersion, Links: links}, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := writeEntry(LinksFile, append(linksBytes, '\n'), 0o644); err != nil {
			return nil, err
		}
	}

	varNames := make([]string, 0, len(varsByStack))
	for name := range varsByStack {
		varNames = append(varNames, name)
	}
	slices.Sort(varNames)
	for _, name := range varNames {
		if err := writeEntry(path.Join("variables", name+".json"), varsByStack[name], 0o600); err != nil {
			return nil, err
		}
	}

	if len(draftMeta) > 0 {
		metaBytes, err := json.MarshalIndent(draftMeta, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := writeEntry("drafts/meta.json", append(metaBytes, '\n'), 0o644); err != nil {
			return nil, err
		}
	}

	if s.host.DraftsDir != "" {
		for _, d := range draftMeta {
			if !ValidName(d.Name) {
				continue
			}
			repoDir := filepath.Join(s.host.DraftsDir, d.Name)
			if _, err := os.Stat(repoDir); err != nil {
				continue
			}
			err := filepath.WalkDir(repoDir, func(p string, de fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if de.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if de.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(repoDir, p)
				if err != nil {
					return err
				}
				info, err := de.Info()
				if err != nil {
					return err
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				tarName := path.Join("drafts", d.Name, filepath.ToSlash(rel))
				mode := int64(info.Mode().Perm())
				if mode == 0 {
					mode = 0o644
				}
				return writeEntry(tarName, data, mode)
			})
			if err != nil {
				return nil, fmt.Errorf("archiving draft %q: %w", d.Name, err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	sealed, err := agefile.SealWithPassphrase(passphrase, gzBuf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("encrypting backup: %w", err)
	}
	return sealed, nil
}

// RestoreBackup decrypts a passphrase-encrypted stacks backup archive and
// restores its drafts, variables (re-sealed to this host's age key), links,
// and stacks. Already installed stacks, drafts, and existing variables.age
// files are left untouched.
func (s *Service) RestoreBackup(ctx context.Context, bundle []byte, passphrase string) (StackRestoreResult, error) {
	if len(bundle) == 0 {
		return StackRestoreResult{}, badBackup("backup file is empty")
	}
	if passphrase == "" {
		return StackRestoreResult{}, httpx.Unprocessable("invalid_passphrase", "passphrase is required")
	}
	plain, err := agefile.OpenWithPassphrase(passphrase, bundle)
	if err != nil {
		if agefile.IsWrongKey(err) {
			return StackRestoreResult{}, httpx.Unprocessable("invalid_passphrase", "incorrect backup passphrase")
		}
		return StackRestoreResult{}, badBackup("could not decrypt backup: %v", err)
	}

	gz, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return StackRestoreResult{}, badBackup("corrupt backup archive: %v", err)
	}
	defer gz.Close()

	tr := tar.NewReader(io.LimitReader(gz, maxBundleUncompressed+1))
	var (
		hasManifest bool
		manifest    bundleManifest
		hasLock     bool
		lock        Lock
		links       []linkRecord
		varsFiles   = map[string]varsFile{}
		draftMeta   []bundleDraftMeta
		draftFiles  = map[string][]bundleExtractedFile{}
		totalBytes  int64
		entries     int
	)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return StackRestoreResult{}, badBackup("reading archive: %v", err)
		}
		entries++
		if entries > maxBundleEntries {
			return StackRestoreResult{}, badBackup("archive contains too many entries")
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
			return StackRestoreResult{}, badBackup("invalid archive path %q", hdr.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBundleUncompressed-totalBytes+1))
		if err != nil {
			return StackRestoreResult{}, badBackup("reading %s: %v", clean, err)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBundleUncompressed {
			return StackRestoreResult{}, badBackup("archive exceeds maximum size")
		}

		switch {
		case clean == "manifest.json":
			if err := json.Unmarshal(data, &manifest); err != nil {
				return StackRestoreResult{}, badBackup("manifest.json: %v", err)
			}
			hasManifest = true
		case clean == LockFile:
			if err := json.Unmarshal(data, &lock); err != nil {
				return StackRestoreResult{}, badBackup("%s: %v", LockFile, err)
			}
			hasLock = true
		case clean == LinksFile:
			var lf linksFile
			if err := json.Unmarshal(data, &lf); err != nil {
				return StackRestoreResult{}, badBackup("%s: %v", LinksFile, err)
			}
			links = lf.Links
		case strings.HasPrefix(clean, "variables/") && strings.HasSuffix(clean, ".json"):
			name := strings.TrimSuffix(strings.TrimPrefix(clean, "variables/"), ".json")
			if !ValidName(name) || strings.Contains(name, "/") {
				return StackRestoreResult{}, badBackup("invalid variables entry %q", clean)
			}
			var vf varsFile
			if err := json.Unmarshal(data, &vf); err != nil {
				return StackRestoreResult{}, badBackup("%s: %v", clean, err)
			}
			if vf.Version != varsFormat {
				return StackRestoreResult{}, badBackup("%s: unsupported variables format %d", clean, vf.Version)
			}
			varsFiles[name] = vf
		case clean == "drafts/meta.json":
			if err := json.Unmarshal(data, &draftMeta); err != nil {
				return StackRestoreResult{}, badBackup("drafts/meta.json: %v", err)
			}
		case strings.HasPrefix(clean, "drafts/"):
			rest := strings.TrimPrefix(clean, "drafts/")
			draftName, rel, ok := strings.Cut(rest, "/")
			if !ok || !ValidName(draftName) || rel == "" {
				return StackRestoreResult{}, badBackup("invalid draft entry %q", clean)
			}
			mode := fs.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o644
			}
			draftFiles[draftName] = append(draftFiles[draftName], bundleExtractedFile{
				rel:  rel,
				data: data,
				mode: mode,
			})
		}
	}

	if !hasManifest || manifest.Version != BundleVersion {
		return StackRestoreResult{}, badBackup("unsupported or missing backup manifest")
	}
	if !hasLock {
		return StackRestoreResult{}, badBackup("backup is missing %s", LockFile)
	}
	if lock.Version != LockVersion {
		return StackRestoreResult{}, badLock("version %d is not supported (this daemon reads version %d)", lock.Version, LockVersion)
	}

	// 1. Restore drafts that do not already exist on this host.
	restoredDrafts, err := s.restoreBundleDrafts(ctx, draftMeta, draftFiles)
	if err != nil {
		return StackRestoreResult{}, err
	}

	// Remap draft stack sources if the backup came from a different DraftsDir.
	if s.host.DraftsDir != "" && manifest.DraftsDir != "" && filepath.Clean(manifest.DraftsDir) != filepath.Clean(s.host.DraftsDir) {
		oldDir := filepath.Clean(manifest.DraftsDir)
		newDir := filepath.Clean(s.host.DraftsDir)
		for i := range lock.Stacks {
			if name := DraftOf(oldDir, lock.Stacks[i].Source); name != "" {
				lock.Stacks[i].Source = strings.Replace(lock.Stacks[i].Source, oldDir, newDir, 1)
				lock.Stacks[i].URL = strings.Replace(lock.Stacks[i].URL, oldDir, newDir, 1)
			}
		}
	}

	// 2. Restore variables.age for stacks that do not already have one on disk,
	// sealed to this host's own age key.
	restoredVars, err := s.restoreBundleVariables(ctx, varsFiles)
	if err != nil {
		return StackRestoreResult{}, err
	}

	// 3. Merge links before Restore runs (so Restore's pruneMissingLinks keeps
	// valid links and drops any targeting missing stacks).
	restoredLinks, err := s.restoreBundleLinks(ctx, links)
	if err != nil {
		return StackRestoreResult{}, err
	}

	// 4. Restore stacks via the standard lock restore path.
	res, err := s.Restore(ctx, lock, "", nil)
	if err != nil {
		return StackRestoreResult{}, err
	}
	if len(restoredDrafts) > 0 {
		res.RestoredDrafts = restoredDrafts
	}
	if len(restoredVars) > 0 {
		res.RestoredVariables = restoredVars
	}
	if restoredLinks > 0 {
		res.RestoredLinks = restoredLinks
	}
	return res, nil
}

type bundleExtractedFile struct {
	rel  string
	data []byte
	mode fs.FileMode
}

func (s *Service) restoreBundleDrafts(ctx context.Context, meta []bundleDraftMeta, files map[string][]bundleExtractedFile) ([]string, error) {
	if s.host.DraftsDir == "" {
		return nil, nil
	}
	metaByName := make(map[string]bundleDraftMeta, len(meta))
	names := make([]string, 0, len(meta))
	for _, m := range meta {
		if ValidName(m.Name) {
			metaByName[m.Name] = m
			names = append(names, m.Name)
		}
	}
	for name := range files {
		if _, ok := metaByName[name]; !ok {
			metaByName[name] = bundleDraftMeta{Name: name, CreatedAt: s.now().UnixMilli()}
			names = append(names, name)
		}
	}
	slices.Sort(names)

	var restored []string
	for _, name := range names {
		draftDir := filepath.Join(s.host.DraftsDir, name)
		_, statErr := os.Stat(draftDir)
		_, dbErr := s.st.Queries().GetDraft(ctx, name)
		if statErr == nil || dbErr == nil {
			continue // draft already exists on this host
		}
		if !errors.Is(dbErr, sql.ErrNoRows) {
			return nil, fmt.Errorf("checking draft %q: %w", name, dbErr)
		}
		list := files[name]
		if len(list) == 0 {
			continue
		}
		for _, f := range list {
			dest := filepath.Join(draftDir, filepath.FromSlash(f.rel))
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return nil, fmt.Errorf("restoring draft %q: %w", name, err)
			}
			if err := os.WriteFile(dest, f.data, f.mode); err != nil {
				return nil, fmt.Errorf("restoring draft %q: %w", name, err)
			}
		}
		m := metaByName[name]
		created := m.CreatedAt
		if created == 0 {
			created = s.now().UnixMilli()
		}
		if err := s.st.Queries().InsertDraft(ctx, store.InsertDraftParams{Name: name, CreatedAt: created}); err != nil {
			return nil, fmt.Errorf("recording draft %q: %w", name, err)
		}
		if m.ForkedFrom != "" || m.ForkedRev != "" {
			if err := s.st.Queries().SetDraftFork(ctx, store.SetDraftForkParams{
				Name:       name,
				ForkedFrom: m.ForkedFrom,
				ForkedRev:  m.ForkedRev,
			}); err != nil {
				return nil, fmt.Errorf("recording draft fork %q: %w", name, err)
			}
		}
		restored = append(restored, name)
	}
	return restored, nil
}

func (s *Service) restoreBundleVariables(ctx context.Context, varsFiles map[string]varsFile) ([]string, error) {
	if len(varsFiles) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(varsFiles))
	for name := range varsFiles {
		names = append(names, name)
	}
	slices.Sort(names)

	s.varsMu.Lock()
	defer s.varsMu.Unlock()
	var restored []string
	for _, name := range names {
		stateDir, err := s.createStateDir(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("restoring variables for stack %q: %w", name, err)
		}
		p := varsFileAt(stateDir)
		if _, err := os.Stat(p); err == nil {
			continue // keep existing variables.age on this host
		}
		if err := s.saveVarsFile(name, varsFiles[name]); err != nil {
			return nil, fmt.Errorf("restoring variables for stack %q: %w", name, err)
		}
		restored = append(restored, name)
	}
	return restored, nil
}

func (s *Service) restoreBundleLinks(ctx context.Context, links []linkRecord) (int, error) {
	if len(links) == 0 {
		return 0, nil
	}
	s.linksMu.Lock()
	defer s.linksMu.Unlock()
	cur, err := s.loadLinkRecordsLocked(ctx)
	if err != nil {
		return 0, fmt.Errorf("reading stack links: %w", err)
	}
	before := len(cur)
	merged := slices.Clone(cur)
	for _, r := range links {
		if ValidName(r.From) && ValidName(r.To) && r.From != r.To {
			merged = mergeLinkRecord(merged, r)
		}
	}
	if err := s.saveLinkRecordsLocked(merged); err != nil {
		return 0, fmt.Errorf("storing stack links: %w", err)
	}
	added := len(merged) - before
	if added < 0 {
		added = 0
	}
	return added, nil
}

func badBackup(f string, a ...any) *httpx.Problem {
	return httpx.Unprocessable("invalid_backup", "stacks backup: "+f, a...)
}
