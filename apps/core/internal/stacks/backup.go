package stacks

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

// A stack's manifest may recommend folders worth backing up and name units
// that run before backup (prepare), after backup (after) and after restore
// (restored). This file is what the backups and restore code read of that:
// where each recommended folder is on the host, the hook units and how to run
// them, built-system validation of the hook units, and a call when a stack
// gains folders.

// Backup folder kinds recorded in stack.json.
const (
	BackupFolderKindState        = "state"
	BackupFolderKindPathVariable = "path_variable"
)

// BackupFolder is one folder a stack recommends backing up, resolved to the
// host directory that holds it.
type BackupFolder struct {
	Stack string
	// Running reports whether the stack's container is up; the backup hook
	// units can only run in a running stack.
	Running bool
	// Prepare is the stack's pre-backup unit, empty when it has none.
	Prepare string
	// After is the stack's post-backup unit, empty when it has none.
	After string
	// Restored is the stack's post-restore unit, empty when it has none.
	Restored string
	// Key names the folder within its stack: the declared path, or the name
	// of the path variable.
	Key   string
	Label string
	// Kind is BackupFolderKindState or BackupFolderKindPathVariable.
	Kind string
	// Variable is the path variable name when Kind is BackupFolderKindPathVariable.
	Variable string
	// ContainerPath is the manifest path when declared by path.
	ContainerPath string
	// HostPath is the directory on the host. Empty when Error is set.
	HostPath string
	Excludes []BackupExclude
	// Error says why the folder has no host path; the other folders are
	// still listed.
	Error string
}

// BackupExclude is a pattern a stack leaves out of a recommended folder.
type BackupExclude struct {
	Pattern string
	Reason  string
}

// prepareTimeout bounds a stack's prepare unit.
const prepareTimeout = 30 * time.Minute

// BackupStack is one installed stack and its recommended backup folders
// (possibly empty when the manifest declares none).
type BackupStack struct {
	Stack    string
	Running  bool
	Prepare  string
	After    string
	Restored string
	Folders  []BackupFolder
}

// BackupStacks lists every installed stack with its recommended folders, from
// the manifest of its current generation (the approved one while nothing is
// built). Stacks without a backup section are included with empty Folders so
// they can still be backed up as a stack unit.
func (s *Service) BackupStacks(ctx context.Context) ([]BackupStack, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BackupStack, 0, len(rows))
	for _, r := range rows {
		bs, err := s.backupStackFor(ctx, r)
		if err != nil {
			s.log.Warn("stack manifest not readable for its backup folders", "stack", r.Name, "error", err)
			continue
		}
		out = append(out, bs)
	}
	return out, nil
}

// backupStackFor is one stack's recommended folders, from the manifest of its
// current generation (the approved one while nothing is built).
func (s *Service) backupStackFor(ctx context.Context, r store.Stack) (BackupStack, error) {
	m, err := s.folderManifest(ctx, r)
	if err != nil {
		return BackupStack{}, err
	}
	var prepare, after, restored string
	if m.Backup != nil {
		prepare = m.Backup.Prepare
		after = m.Backup.After
		restored = m.Backup.Restored
	}
	running := s.isRunning(ctx, r.Name)
	return BackupStack{
		Stack:    r.Name,
		Running:  running,
		Prepare:  prepare,
		After:    after,
		Restored: restored,
		Folders:  s.backupFoldersFor(ctx, r, m, running, prepare, after, restored),
	}, nil
}

// backupFoldersFor resolves the manifest's recommended folders of stack r to
// host paths, carrying the hook units alongside each folder.
func (s *Service) backupFoldersFor(ctx context.Context, r store.Stack, m Manifest, running bool, prepare, after, restored string) []BackupFolder {
	bs := []BackupFolder{}
	dirs := m.BackupDirs()
	if len(dirs) == 0 {
		return bs
	}
	ev := viewEnabledRow(r, m)
	vars, folders, verr := s.loadBinds(r.Name)
	for _, d := range dirs {
		f := BackupFolder{
			Stack: r.Name, Running: running,
			Prepare: prepare, After: after, Restored: restored,
			Key: d.Key(), Label: d.Label,
			Kind:          BackupFolderKindState,
			Variable:      d.Variable,
			ContainerPath: d.Path,
			Excludes:      make([]BackupExclude, 0, len(d.Exclude)),
		}
		if d.Variable != "" {
			f.Kind = BackupFolderKindPathVariable
		}
		for _, x := range d.Exclude {
			f.Excludes = append(f.Excludes, BackupExclude(x))
		}
		if verr != nil && (d.Variable != "" || len(ev.effective.pathVars()) > 0) {
			// Without the stored values a path's host directory is unknown.
			f.Error = fmt.Sprintf("the stack's variables cannot be read: %v", verr)
		} else if p, kind, varName, err := s.backupHostPath(r.Name, ev, vars, folders, d); err != nil {
			f.Error = err.Error()
		} else {
			f.HostPath = p
			f.Kind = kind
			f.Variable = varName
		}
		bs = append(bs, f)
	}
	return bs
}

// BackupFolders lists the folders every installed stack recommends, from the
// manifest of its current generation (the approved one while nothing is
// built). A folder that cannot be resolved carries an Error; the call fails
// only when the stacks cannot be read at all.
func (s *Service) BackupFolders(ctx context.Context) ([]BackupFolder, error) {
	list, err := s.BackupStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := []BackupFolder{}
	for _, bs := range list {
		out = append(out, bs.Folders...)
	}
	return out, nil
}

// backupHostPath is where the recommended folder d of stack name is on the
// host: a variable's host directory, a path under a bind mapped through the
// bind, or a path in the stack's root. It also reports whether the resolved
// path belongs to a path variable or to the stack's state root.
func (s *Service) backupHostPath(name string, ev enabledView, vars []storedVar, folders []storedFolder, d BackupDir) (hostPath, kind, varName string, err error) {
	if d.Variable != "" {
		v, ok := ev.manifest.Variable(d.Variable)
		if !ok || v.Kind != VarPath {
			return "", "", "", fmt.Errorf("%s is not a path variable of the stack", d.Variable)
		}
		if ev.grantDeclined(StorageGrant{Variable: v}.GrantKey()) {
			return "", "", "", fmt.Errorf("the storage grant for %s is declined", d.Variable)
		}
		value, src := resolve(v, vars, s.host.StateDir)
		if src == SourceUnset {
			return "", "", "", fmt.Errorf("the path %s has no value", d.Variable)
		}
		p, err := within(value, value)
		return p, BackupFolderKindPathVariable, d.Variable, err
	}
	// The longest mount at or above the path is the bind that holds it.
	var bind *hostBind
	for _, b := range lenientBinds(ev.effective, vars, folders, s.host.StateDir) {
		if _, ok := under(d.Path, []string{b.Mount}); ok && (bind == nil || len(b.Mount) > len(bind.Mount)) {
			bc := b
			bind = &bc
		}
	}
	if bind != nil {
		p, err := within(bind.Host, filepath.Join(bind.Host, strings.TrimPrefix(d.Path, bind.Mount)))
		if err != nil {
			return "", "", "", err
		}
		for _, v := range ev.effective.pathVars() {
			if v.Mount == bind.Mount {
				return p, BackupFolderKindPathVariable, v.Name, nil
			}
		}
		return p, BackupFolderKindState, "", nil
	}
	if v, ok := mountOf(ev.manifest, d.Path); ok {
		if ev.grantDeclined(StorageGrant{Variable: v}.GrantKey()) {
			return "", "", "", fmt.Errorf("the storage grant for %s that holds %s is declined", v.Name, d.Path)
		}
		return "", "", "", fmt.Errorf("the path %s that holds %s has no value", v.Name, d.Path)
	}
	stateDir, err := s.stateDirRead(context.Background(), name)
	if err != nil {
		return "", "", "", err
	}
	root := filepath.Join(stateDir, "root")
	p, err := within(root, filepath.Join(root, d.Path))
	return p, BackupFolderKindState, "", err
}

// BackupSnapshotData gathers the metadata and decrypted settings of stack name
// for /homelab/stack.json in a restic stack snapshot.
func (s *Service) BackupSnapshotData(ctx context.Context, name string) (stackbackup.SnapshotData, error) {
	r, err := s.row(ctx, name)
	if err != nil {
		return stackbackup.SnapshotData{}, err
	}
	disabled, declined := storedEnabled(r)
	url := r.ApprovedUrl
	if url == "" {
		url = r.FetchedUrl
	}
	commit := r.ApprovedRev
	if commit == "" {
		commit = r.FetchedRev
	}
	rawManifest := r.ApprovedManifest
	if rawManifest == "" {
		rawManifest = r.FetchedManifest
	}
	minVersion := r.ApprovedMinVersion
	if minVersion == "" {
		minVersion = r.FetchedMinVersion
	}
	vf, err := s.loadStored(r.Name)
	if err != nil {
		return stackbackup.SnapshotData{}, fmt.Errorf("read variables for stack %s: %w", r.Name, err)
	}
	allLinks, err := s.loadLinkRecords(ctx)
	if err != nil {
		return stackbackup.SnapshotData{}, fmt.Errorf("read links for stack %s: %w", r.Name, err)
	}
	out := stackbackup.SnapshotData{
		Name:           r.Name,
		Source:         r.Source,
		URL:            url,
		Commit:         commit,
		Manifest:       json.RawMessage(rawManifest),
		MinVersion:     minVersion,
		Subnet:         r.Subnet,
		Autostart:      r.Autostart != 0,
		WantRunning:    r.WantRunning != 0,
		Label:          r.Label,
		QuietUpdates:   r.QuietUpdates,
		MaskedUnits:    disabled,
		DeclinedGrants: declined,
		Nixpkgs:        r.Nixpkgs,
		NixpkgsRev:     r.NixpkgsRev,
		SSHKey:         r.SshKey,
		Variables:      make([]stackbackup.Var, 0, len(vf.Variables)),
		Links:          []stackbackup.Link{},
		AddedFolders:   make([]stackbackup.AddedFolder, 0, len(vf.Folders)),
		Egress:         make([]stackbackup.Egress, 0, len(vf.Egress)),
	}
	for _, v := range vf.Variables {
		out.Variables = append(out.Variables, stackbackup.Var{
			Name: v.Name, Value: v.Value, Secret: v.Secret, ReadOnly: v.ReadOnly, UpdatedAt: v.UpdatedAt,
		})
	}
	for _, lr := range allLinks {
		if lr.From == r.Name || lr.To == r.Name {
			out.Links = append(out.Links, stackbackup.Link{
				From: lr.From, To: lr.To, TwoWay: lr.TwoWay, UpdatedAt: lr.UpdatedAt,
			})
		}
	}
	for _, af := range vf.Folders {
		out.AddedFolders = append(out.AddedFolders, stackbackup.AddedFolder{
			Host: af.Host, Mount: af.Mount, ReadOnly: af.ReadOnly, UpdatedAt: af.UpdatedAt,
		})
	}
	for _, eg := range vf.Egress {
		out.Egress = append(out.Egress, stackbackup.Egress{
			To: eg.To, Port: eg.Port, PortEnd: eg.PortEnd, Proto: eg.Proto, UpdatedAt: eg.UpdatedAt,
		})
	}
	return out, nil
}

// lenientBinds are hostBinds without its refusal: a path variable with no
// value simply has no bind.
func lenientBinds(m Manifest, vars []storedVar, folders []storedFolder, stateDir string) []hostBind {
	var out []hostBind
	for _, d := range m.pathVars() {
		if value, src := resolve(d, vars, stateDir); src != SourceUnset {
			out = append(out, hostBind{value, d.Mount, d.ReadOnly || narrowed(d, vars)})
		}
	}
	return withFolders(m, out, folders)
}

// mountOf is the path variable without a value whose mount holds p. Its
// directory inside the stack's root is not where the data would be.
func mountOf(m Manifest, p string) (Variable, bool) {
	for _, v := range m.pathVars() {
		if _, ok := under(p, []string{v.Mount}); ok {
			return v, true
		}
	}
	return Variable{}, false
}

// within resolves the symlinks of p, as far as p exists, and refuses a
// result outside root. A stack owns its root and its binds, so a link in
// them can point anywhere; an absolute one resolves against the host's root
// when followed from the host.
func within(root, p string) (string, error) {
	realRoot, err := storage.ResolveExisting(root)
	if err != nil {
		return "", err
	}
	real, err := storage.ResolveExisting(p)
	if err != nil {
		return "", err
	}
	if _, ok := under(real, []string{realRoot}); !ok {
		return "", fmt.Errorf("%s leads to %s, outside %s", p, real, root)
	}
	return real, nil
}

// BackupHooks returns the backup and restore hook units of stack, from the
// manifest of its current generation (the approved one while nothing is built).
func (s *Service) BackupHooks(ctx context.Context, stack string) (stackbackup.Hooks, error) {
	r, err := s.row(ctx, stack)
	if err != nil {
		return stackbackup.Hooks{}, err
	}
	m, err := s.folderManifest(ctx, r)
	if err != nil {
		return stackbackup.Hooks{}, err
	}
	if m.Backup == nil {
		return stackbackup.Hooks{}, nil
	}
	return stackbackup.Hooks{
		Prepare:  m.Backup.Prepare,
		After:    m.Backup.After,
		Restored: m.Backup.Restored,
	}, nil
}

// CheckBackupUnits verifies that any backup.after and backup.restored units m
// declares exist as unmasked, startable units in the built NixOS system at
// systemPath.
func CheckBackupUnits(systemPath string, m Manifest) error {
	if m.Backup == nil {
		return nil
	}
	for _, h := range []struct{ field, unit string }{
		{"backup.after", m.Backup.After},
		{"backup.restored", m.Backup.Restored},
	} {
		if h.unit == "" {
			continue
		}
		if strings.HasSuffix(h.unit, "@.service") {
			return fmt.Errorf("%s: %q is a template unit without an instance name", h.field, h.unit)
		}
		if !systemHasUnit(systemPath, h.unit) {
			return fmt.Errorf("%s: unit %q does not exist in the stack's system", h.field, h.unit)
		}
	}
	return nil
}

// systemHasUnit reports whether unit is an unmasked .service unit in the built
// NixOS system at systemPath. A template instance such as foo@bar.service
// matches either the instance unit or the template foo@.service.
func systemHasUnit(systemPath, unit string) bool {
	etcDir := filepath.Join(systemPath, "etc", "systemd", "system")
	libDir := filepath.Join(systemPath, "systemd", "lib", "systemd", "system")
	if unitMasked(etcDir, unit) {
		return false
	}
	if unitFileExists(etcDir, unit) || unitFileExists(libDir, unit) {
		return true
	}
	if prefix, _, ok := strings.Cut(unit, "@"); ok && prefix != "" {
		tmpl := prefix + "@.service"
		if unitMasked(etcDir, tmpl) {
			return false
		}
		return unitFileExists(etcDir, tmpl) || unitFileExists(libDir, tmpl)
	}
	return false
}

func unitMasked(dir, unit string) bool {
	target, err := os.Readlink(filepath.Join(dir, unit))
	return err == nil && target == "/dev/null"
}

func unitFileExists(dir, unit string) bool {
	if unitMasked(dir, unit) {
		return false
	}
	fi, err := os.Stat(filepath.Join(dir, unit))
	return err == nil && fi.Mode().IsRegular()
}

// RunPrepare starts unit inside the running stack and waits for it to
// finish. The unit is a oneshot, so start returns when its job is done and
// fails when the job did.
func (s *Service) RunPrepare(ctx context.Context, stack, unit string) error {
	return s.runBackupUnit(ctx, "prepare", stack, unit)
}

// RunAfter starts the stack's post-backup unit inside the running stack and
// waits for it to finish.
func (s *Service) RunAfter(ctx context.Context, stack, unit string) error {
	return s.runBackupUnit(ctx, "post-backup", stack, unit)
}

// RunRestored starts the stack's post-restore unit inside the running stack
// and waits for it to finish.
func (s *Service) RunRestored(ctx context.Context, stack, unit string) error {
	return s.runBackupUnit(ctx, "post-restore", stack, unit)
}

func (s *Service) runBackupUnit(ctx context.Context, kind, stack, unit string) error {
	if !ValidName(stack) || !unitRE.MatchString(unit) {
		return fmt.Errorf("%s unit %q in stack %q: not a stack and a .service unit name", kind, unit, stack)
	}
	if s.frozen(ctx, stack) {
		return fmt.Errorf("%s unit %s in stack %s: the stack is frozen", kind, unit, stack)
	}
	if _, err := s.run(ctx, prepareTimeout, "systemctl", "--machine="+stack, "start", "--", unit); err != nil {
		return fmt.Errorf("%s unit %s in stack %s failed: %w", kind, unit, stack, err)
	}
	s.log.Info("stack "+kind+" unit ran", "stack", stack, "unit", unit)
	return nil
}

// OnBackupFoldersAdded registers fn, called once when an install or update
// of a stack ends healthy and its new generation recommends folders the
// generation before did not (all of them after an install). keys are those
// folders' keys. fn runs on the operation's goroutine.
func (s *Service) OnBackupFoldersAdded(fn func(ctx context.Context, stack string, keys []string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backupAdded = fn
}

// addedBackupKeys are the recommended folders of next that prev does not
// declare.
func addedBackupKeys(prev, next Manifest) []string {
	var keys []string
	for _, d := range next.BackupDirs() {
		if !slices.ContainsFunc(prev.BackupDirs(), func(o BackupDir) bool { return o.Key() == d.Key() }) {
			keys = append(keys, d.Key())
		}
	}
	return keys
}

// backupFoldersAdded tells the registered listener what generation g
// recommends beyond prev (nil after an install). A manifest that cannot be
// read tells nothing: the folders still show as not backed up.
func (s *Service) backupFoldersAdded(ctx context.Context, name string, prev *store.StackGeneration, g store.StackGeneration) {
	s.mu.Lock()
	fn := s.backupAdded
	s.mu.Unlock()
	if fn == nil {
		return
	}
	next, err := s.genManifest(&g)
	if err != nil {
		return
	}
	var before Manifest
	if prev != nil {
		if before, err = s.genManifest(prev); err != nil {
			return
		}
	}
	if keys := addedBackupKeys(before, next); len(keys) > 0 {
		fn(ctx, name, keys)
	}
}

// FolderUsers lists, per installed stack, the host directories bound into
// it: storage grants and path variables with a value.
func (s *Service) FolderUsers(ctx context.Context) (map[string][]string, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range rows {
		loc := s.resolveState(ctx, r.Name)
		if !loc.OnSystem && loc.Path != "" {
			out[r.Name] = append(out[r.Name], loc.Path)
		}
		m, err := s.folderManifest(ctx, r)
		if err != nil {
			continue
		}
		eff := viewEnabledRow(r, m).effective
		vars, folders, err := s.loadBinds(r.Name)
		if err != nil {
			continue
		}
		for _, b := range lenientBinds(eff, vars, folders, s.host.StateDir) {
			out[r.Name] = append(out[r.Name], b.Host)
		}
	}
	return out, nil
}

// HostFolders lists each installed stack's App Data directory and bind
// sources for the file browser. Unreadable manifests or variables only
// prevent listing the bind sources.
func (s *Service) HostFolders(ctx context.Context) ([]string, error) {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if path, err := s.stateDirRead(ctx, r.Name); err == nil {
			// A symlink in place of the state directory must not grant access to its target.
			if dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0); err == nil {
				dir.Close()
				out = append(out, path)
			}
		}
		m, err := s.folderManifest(ctx, r)
		if err != nil {
			continue
		}
		eff := viewEnabledRow(r, m).effective
		vars, folders, err := s.loadBinds(r.Name)
		if err != nil {
			continue
		}
		for _, b := range lenientBinds(eff, vars, folders, s.host.StateDir) {
			out = append(out, b.Host)
		}
	}
	return out, nil
}

// CheckSubvolumeDelete checks stopped stacks too. Unlike FolderUsers, a
// partial answer is unsafe and a Samba share alone is not a dependency.
func (s *Service) CheckSubvolumeDelete(ctx context.Context, target string) error {
	rows, err := s.st.Queries().ListStacks(ctx)
	if err != nil {
		return fmt.Errorf("list stacks: %w", err)
	}
	for _, r := range rows {
		approved, fetched, err := s.manifests(r)
		if err != nil {
			return fmt.Errorf("read the manifest for stack %s: %w", r.Name, err)
		}
		if !approved.Present {
			approved = fetched
		}
		// During an update the current generation can have different
		// storage grants from the already approved revision.
		current := approved
		if r.Generation != 0 {
			current, err = s.runningManifest(ctx, r)
			if err != nil {
				return fmt.Errorf("read the manifest for stack %s: %w", r.Name, err)
			}
		}
		vars, folders, err := s.loadBinds(r.Name)
		if err != nil {
			return fmt.Errorf("read the directory bindings for stack %s: %w", r.Name, err)
		}
		if err := s.checkStoredBinds(r, approved, vars, folders, target); err != nil {
			return err
		}
		if r.Generation != 0 {
			if err := s.checkStoredBinds(r, current, vars, folders, target); err != nil {
				return err
			}
		}

		// Bind changes take effect at restart. The current container can
		// still have a directory that is absent from the saved settings.
		if err := s.checkBootedBinds(ctx, r, target, isSamba(current)); err != nil {
			return err
		}
	}
	return nil
}

func isSamba(m Manifest) bool {
	return m.Name == "samba" && m.AddedFolders != nil && m.AddedFolders.Under == "/shares"
}

func (s *Service) checkStoredBinds(r store.Stack, m Manifest, vars []storedVar, folders []storedFolder, target string) error {
	// Identify shares by the manifest, not the installed name. Keep
	// checking path variables and any binds outside the share directory.
	if isSamba(m) {
		folders = slices.DeleteFunc(slices.Clone(folders), func(f storedFolder) bool { return filepath.Dir(f.Mount) == "/shares" })
	}
	binds, err := hostBinds(viewEnabledRow(r, m).effective, vars, folders, s.host.StateDir)
	if err != nil {
		return fmt.Errorf("check the directory bindings for stack %s: %w", r.Name, err)
	}
	for _, bind := range binds {
		used, err := storage.OverlapsSubvolume(target, bind.Host)
		if err != nil {
			return fmt.Errorf("check stack %s: %w", r.Name, err)
		}
		if used {
			return fmt.Errorf("change or remove the binding for %s in stack %s first", bind.Host, r.Name)
		}
	}
	return nil
}

func (s *Service) checkBootedBinds(ctx context.Context, r store.Stack, target string, samba bool) error {
	var args []string
	if r.BootedArgs != "" {
		if err := json.Unmarshal([]byte(r.BootedArgs), &args); err != nil {
			return fmt.Errorf("read the running bindings for stack %s: %w", r.Name, err)
		}
	}
	for _, arg := range args {
		flag, spec, _ := strings.Cut(arg, "=")
		if flag != "--bind" && flag != "--bind-ro" {
			continue
		}
		host, rest, _ := strings.Cut(spec, ":")
		mount, _, _ := strings.Cut(rest, ":")
		if samba && filepath.Dir(mount) == "/shares" {
			continue
		}
		used, err := storage.OverlapsSubvolume(target, host)
		if err != nil {
			return fmt.Errorf("check stack %s: %w", r.Name, err)
		}
		if used && !s.isStopped(ctx, r.Name) {
			return fmt.Errorf("restart stack %s to release %s first", r.Name, host)
		}
	}
	return nil
}
