package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"homelab-ngx.com/core/internal/config"
	"homelab-ngx.com/core/internal/storage/bcachefs"
)

// An array is a bcachefs file system the daemon records. Each has a role,
// pool (bulk storage) or cache (app data), a fixed mount path by role and
// number (/pool, /pool2 … /pool9, /cache … /cache9) on a folder the image
// ships, and a free label for display. The role sets the defaults when it is
// made and how the Storage page groups it; it restricts nothing.

// Array roles.
const (
	RolePool  = "pool"
	RoleCache = "cache"
)

// MaxArrays is how many arrays of one role a host can have: the image ships
// that many mount points of each.
const MaxArrays = 9

// AppdataDir and SnapshotsDir are folders at an array's root that no
// stack's path may be: where stacks keep their state, and the snapshots a
// backup run reads. The file browser does not show the snapshots.
const (
	AppdataDir   = "appdata"
	SnapshotsDir = ".snapshots"
)

// MaxLabel is the longest label, in characters.
const MaxLabel = 40

var (
	// ErrNoMountPoint is an array past the ninth of its role, or one made on
	// an image that has no mount points for arrays yet.
	ErrNoMountPoint = errors.New("no free mount point for the array")
	// ErrRole is a role that is not pool or cache.
	ErrRole = errors.New("an array's role is pool or cache")
	// ErrLabel is a label that is too long or has control characters.
	ErrLabel = errors.New("a label is up to 40 characters, without control characters")
	// ErrEncrypted is an import of an encrypted bcachefs.
	ErrEncrypted = errors.New("the file system is encrypted, which is not supported yet")
	// ErrMemberMissing is an import of a bcachefs with a member that is not here.
	ErrMemberMissing = errors.New("a member of the file system is missing")
	// ErrRecorded is an import of a bcachefs that is an array already.
	ErrRecorded = errors.New("the file system is an array already")
)

var arrayPathRE = regexp.MustCompile(`^/(pool|cache)([2-9])?$`)

// ArrayPath is where the n-th array of a role mounts: /pool, /pool2 … /pool9.
func ArrayPath(role string, n int) string {
	if n <= 1 {
		return "/" + role
	}
	return "/" + role + strconv.Itoa(n)
}

// IsArrayPath reports whether path is one of the image's array mount points.
func IsArrayPath(path string) bool { return arrayPathRE.MatchString(path) }

// validRole is r when it is a role.
func validRole(r string) error {
	if r != RolePool && r != RoleCache {
		return fmt.Errorf("%w: %q", ErrRole, r)
	}
	return nil
}

// cleanLabel trims a label and checks it; "" stays "".
func cleanLabel(l string) (string, error) {
	l = strings.TrimSpace(l)
	if utf8.RuneCountInString(l) > MaxLabel || strings.ContainsFunc(l, unicode.IsControl) {
		return "", ErrLabel
	}
	return l, nil
}

// defaultLabel is the label an array at path gets without one: Pool, Pool 2,
// Cache …
func defaultLabel(path string) string {
	m := arrayPathRE.FindStringSubmatch(path)
	if m == nil {
		return "Pool"
	}
	l := strings.ToUpper(m[1][:1]) + m[1][1:]
	if m[2] != "" {
		l += " " + m[2]
	}
	return l
}

// DefaultCopies is how many copies an array of role is made with on n
// disks: a Cache keeps one; a Pool two, or one on a single disk.
func DefaultCopies(role string, n int) int {
	if role == RoleCache || n < 2 {
		return 1
	}
	return 2
}

// nextMountPath is the lowest free mount path of role: not recorded for
// another array, nothing mounted there, and shipped by the image.
func (s *Service) nextMountPath(role string, pools []bcachefs.Pool) (string, error) {
	taken := map[string]bool{}
	for _, p := range s.cfg.Current().Pools {
		taken[p.Mountpoint] = true
		taken[p.MountedAt()] = true
	}
	for _, p := range pools {
		if p.Mountdir != "" {
			taken[p.Mountdir] = true
		}
	}
	for n := 1; n <= MaxArrays; n++ {
		path := ArrayPath(role, n)
		if taken[path] || !s.isDir(path) {
			continue
		}
		return path, nil
	}
	return "", fmt.Errorf("%w: every %s mount point is taken or the image has none", ErrNoMountPoint, role)
}

// ArrayPaths are where the recorded arrays mount now, including the ones
// that still mount under MountRoot until they move.
func (s *Service) ArrayPaths() []string {
	var out []string
	for _, p := range s.cfg.Current().Pools {
		out = append(out, p.MountedAt())
	}
	return out
}

// Rename changes an array's label, and nothing else.
func (s *Service) Rename(ctx context.Context, uuid, label string) error {
	sp, ok := s.cfg.Current().Pool(uuid)
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownPool, uuid)
	}
	l, err := cleanLabel(label)
	if err != nil {
		return err
	}
	if l == "" {
		l = defaultLabel(sp.Mountpoint)
	}
	sp.Label = l
	defer s.invalidate()
	_, err = s.cfg.UpsertPool(ctx, sp)
	return err
}

// ImportRequest adopts a bcachefs no array records.
type ImportRequest struct {
	Uuid  string `json:"uuid" minLength:"1" doc:"The file system's UUID, from the status's found list."`
	Role  string `json:"role" enum:"pool,cache"`
	Label string `json:"label,omitempty" maxLength:"160" doc:"Empty: the role's default, such as Pool 2."`
}

// Import records a bcachefs that no array records, with its data and its own
// settings (copies, compression, targets, labels, subvolumes) as they are,
// and mounts it by UUID at the next mount path of role. It is refused when
// a member is missing, or when it is encrypted.
func (s *Service) Import(ctx context.Context, in ImportRequest) (Pool, error) {
	s.poolMu.Lock()
	defer s.poolMu.Unlock()
	if err := validRole(in.Role); err != nil {
		return Pool{}, err
	}
	label, err := cleanLabel(in.Label)
	if err != nil {
		return Pool{}, err
	}
	if _, ok := s.cfg.Current().Pool(in.Uuid); ok {
		return Pool{}, fmt.Errorf("%w: %s", ErrRecorded, in.Uuid)
	}
	pools, err := s.bc.DiscoverPools(ctx)
	if err != nil {
		return Pool{}, err
	}
	i := slices.IndexFunc(pools, func(p bcachefs.Pool) bool { return p.UUID == in.Uuid })
	if i < 0 {
		return Pool{}, fmt.Errorf("%w: %q", ErrUnknownPool, in.Uuid)
	}
	fs := pools[i]
	if fs.Encrypted {
		return Pool{}, ErrEncrypted
	}
	if len(fs.Missing) > 0 {
		return Pool{}, fmt.Errorf("%w: %s", ErrMemberMissing, strings.Join(fs.Missing, ", "))
	}
	if fs.State == "mounted" {
		return Pool{}, fmt.Errorf("%w: it is mounted at %s; unmount it first", ErrPoolState, fs.Mountdir)
	}
	path, err := s.nextMountPath(in.Role, pools)
	if err != nil {
		return Pool{}, err
	}
	if label == "" {
		label = defaultLabel(path)
	}
	defer s.invalidate()
	if err := s.bc.MountUUID(ctx, fs.UUID, path); err != nil {
		return Pool{}, err
	}
	rec := config.Pool{UUID: fs.UUID, Mountpoint: path, Role: in.Role, Label: label, AutoMount: true}
	if _, err := s.cfg.UpsertPool(ctx, rec); err != nil {
		return Pool{}, err
	}
	return s.statusPool(ctx, fs.UUID)
}

// RestoredArray is one array a server snapshot recorded.
type RestoredArray struct {
	UUID  string
	Role  string
	Label string
}

// What RestoreArrays did with one array.
const (
	ArrayRelabelled = "relabelled"
	ArrayImported   = "imported"
	ArrayNotFound   = "not_found"
	ArrayFailed     = "failed"
)

// RestoredArrayResult is what RestoreArrays did with one array, and why it
// failed.
type RestoredArrayResult struct {
	UUID    string
	Label   string
	Outcome string
	Error   string
}

// RestoreArrays brings back a server snapshot's array names: an array this
// server records takes the snapshot's label (its role and mount path stay);
// a file system no array records, such as the old server's disks in a
// rebuilt one, is imported with the snapshot's role and label; an array not
// on this server is reported. Arrays the snapshot does not name stay as they
// are.
func (s *Service) RestoreArrays(ctx context.Context, in []RestoredArray) []RestoredArrayResult {
	out := make([]RestoredArrayResult, 0, len(in))
	for _, a := range in {
		r := RestoredArrayResult{UUID: a.UUID, Label: a.Label}
		var err error
		if _, ok := s.cfg.Current().Pool(a.UUID); ok {
			r.Outcome = ArrayRelabelled
			err = s.Rename(ctx, a.UUID, a.Label)
		} else {
			r.Outcome = ArrayImported
			_, err = s.Import(ctx, ImportRequest{Uuid: a.UUID, Role: a.Role, Label: a.Label})
		}
		switch {
		case errors.Is(err, ErrUnknownPool):
			r.Outcome = ArrayNotFound
		case err != nil:
			r.Outcome, r.Error = ArrayFailed, err.Error()
		}
		out = append(out, r)
	}
	return out
}

// statusPool is the array uuid as the status shows it.
func (s *Service) statusPool(ctx context.Context, uuid string) (Pool, error) {
	s.invalidate()
	st, err := s.Status(ctx)
	if err != nil {
		return Pool{}, err
	}
	for _, p := range st.Pools {
		if p.Uuid == uuid {
			return p, nil
		}
	}
	return Pool{}, fmt.Errorf("%w: %q is not listed", ErrUnknownPool, uuid)
}

// ---- the move from /var/mnt ----

// PathRewriter changes stored paths under one folder to another: the stacks'
// path variables and added folders, the backups' sources.
type PathRewriter interface {
	RewritePaths(ctx context.Context, from, to string) error
}

// UseRewriters sets what rewrites stored paths when an array moves.
func (s *Service) UseRewriters(r ...PathRewriter) { s.rewriters = r }

// moveLegacy moves each array that still mounts under MountRoot (made before
// roles) to its mount path, once the image ships that folder: it rewrites
// the paths stored under the old one, records the new one, and leaves the
// old one as a symlink to it, so a path nothing rewrote still resolves. An
// array that is mounted at its old path is left for the next start.
func (s *Service) moveLegacy(ctx context.Context) {
	var legacy []config.Pool
	for _, p := range s.cfg.Current().Pools {
		if p.Legacy != "" {
			legacy = append(legacy, p)
		}
	}
	if len(legacy) == 0 {
		return
	}
	pools, err := s.bc.DiscoverPools(ctx)
	if err != nil {
		s.log.Warn("arrays not moved to their mount paths: discovery failed", "error", err)
		return
	}
	for _, p := range legacy {
		if !s.isDir(p.Mountpoint) {
			s.log.Info("array stays at its old path until the image has "+p.Mountpoint, "uuid", p.UUID, "path", p.Legacy)
			continue
		}
		if slices.ContainsFunc(pools, func(d bcachefs.Pool) bool { return d.Mountdir == p.Legacy }) {
			s.log.Warn("array not moved: it is mounted at its old path", "uuid", p.UUID, "path", p.Legacy)
			continue
		}
		if err := s.moveOne(ctx, p); err != nil {
			s.log.Error("array not moved to its mount path", "uuid", p.UUID, "from", p.Legacy, "to", p.Mountpoint, "error", err)
			continue
		}
		s.log.Info("array moved to its mount path", "uuid", p.UUID, "from", p.Legacy, "to", p.Mountpoint)
	}
	s.invalidate()
}

func (s *Service) moveOne(ctx context.Context, p config.Pool) error {
	for _, r := range s.rewriters {
		if err := r.RewritePaths(ctx, p.Legacy, p.Mountpoint); err != nil {
			return err
		}
	}
	s.rewriteSizes(ctx, p.Legacy, p.Mountpoint)
	old := p.Legacy
	p.Legacy = ""
	if _, err := s.cfg.UpsertPool(ctx, p); err != nil {
		return err
	}
	// The old folder is empty and guarded while the array is not mounted.
	if err := s.bc.ClearImmutable(ctx, old); err != nil {
		s.log.Debug("chattr -i failed (directory may not be immutable)", "path", old, "error", err)
	}
	if err := s.rmdir(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("the old folder stays: no symlink to the array", "path", old, "error", err)
		return nil
	}
	if err := s.symlink(p.Mountpoint, old); err != nil {
		s.log.Warn("no symlink from the old folder to the array", "path", old, "error", err)
	}
	return nil
}

// rewriteSizes keys the measured folder sizes under from by to.
func (s *Service) rewriteSizes(ctx context.Context, from, to string) {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	changed := false
	for k, v := range s.sizes {
		if n, ok := Rebase(k, from, to); ok {
			delete(s.sizes, k)
			s.sizes[n] = v
			changed = true
		}
	}
	if changed {
		s.saveSizesLocked(ctx)
	}
}

// Rebase is path with its folder from replaced by to; false when path is
// not from or under it.
func Rebase(path, from, to string) (string, bool) {
	if path == from {
		return to, true
	}
	if rest, ok := strings.CutPrefix(path, from+"/"); ok {
		return to + "/" + rest, true
	}
	return path, false
}
