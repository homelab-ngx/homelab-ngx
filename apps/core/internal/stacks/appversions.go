package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/store"
)

// A stack's nixpkgs channel moves about daily, and most moves change
// nothing the operator would notice: a library, a rebuild. A manifest
// (version 13) names what its apps are (services[].package). When the
// channel moves, the scheduled update check evaluates the stack's own
// system at the new commit, the same wrapper flake the build uses, and
// reads each named app's version from it, so the stack's overlays and
// overrides count. It evaluates only: nothing is built or substituted.
// That is a whole NixOS evaluation, so it runs once per stack commit and
// nixpkgs commit, one stack at a time, and only on the check's schedule.
// A build stores the versions of what it built on the generation.
// Comparing the two tells an app update (a version changes) from a
// dependency-only one (none does), which is not notified and may be
// applied without asking (quiet.go).
//
// A package is read from the evaluated system: "config.<option path>" from
// its config, such as config.services.mealie.package; anything else from
// its pkgs, such as mealie or python3Packages.example.

// packageRE is an attribute path of up to eight names. No quotes or
// interpolation, so a path can be written into a Nix string as it is.
var packageRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(\.[A-Za-z_][A-Za-z0-9_-]*){0,7}$`)

// appFailLimit is how many scheduled checks in a row may fail to read a
// stack's app versions for the same commits before the operator hears of
// it, once: four is about a day. Until then, and after, the update is not
// notified as a package update; each check tries again.
const appFailLimit = 4

// appEvalTimeout bounds one evaluation: it may fetch nixpkgs's source first.
const appEvalTimeout = 10 * time.Minute

// appPackages are the packages m's services name, each once, in order.
func (m Manifest) appPackages() []string {
	var out []string
	for _, s := range m.Services {
		if s.Package != "" && !slices.Contains(out, s.Package) {
			out = append(out, s.Package)
		}
	}
	return out
}

// appVersions is what is stored in app_versions: the named apps' versions
// in the system of one stack commit and nixpkgs commit. Error says why the
// last read failed (an evaluation error, or a package without a version),
// and Failures how many reads in a row failed for these commits; such a
// record is read again at the next scheduled check.
type appVersions struct {
	Rev        string            `json:"rev"`
	NixpkgsRev string            `json:"nixpkgs_rev"`
	Versions   map[string]string `json:"versions"`
	Error      string            `json:"error,omitempty"`
	Failures   int               `json:"failures,omitempty"`
	// Images are the system's containers (virtualisation.oci-containers),
	// by name, with what their image says of its version (imageversion.go).
	// ImagesRead: the evaluation read them, even when there are none.
	Images     map[string]imageVersion `json:"images,omitempty"`
	ImagesRead bool                    `json:"images_read,omitempty"`
}

// imageVersion is a container's image and its version; Version is "" when
// the image does not say one reliably. Read: it was asked; Error: why the
// asking failed, which the next check tries again.
type imageVersion struct {
	Image   string `json:"image"`
	Version string `json:"version,omitempty"`
	Read    bool   `json:"read,omitempty"`
	Error   string `json:"error,omitempty"`
}

// imageKey prefixes a container's name in the evaluation's answer; a
// package path holds no colon.
const imageKey = "image:"

// failing reports whether a's reads for rev and nixpkgsRev failed
// appFailLimit times or more.
func (a appVersions) failing(rev, nixpkgsRev string) bool {
	return a.Error != "" && a.Rev == rev && a.NixpkgsRev == nixpkgsRev && a.Failures >= appFailLimit
}

func readAppVersions(s string) appVersions {
	var a appVersions
	if s != "" {
		_ = json.Unmarshal([]byte(s), &a)
	}
	return a
}

func (a appVersions) encode() string {
	b, _ := json.Marshal(a)
	return string(b)
}

// covers reports whether a was read for the commits rev and nixpkgsRev,
// for every package of pkgs.
func (a appVersions) covers(rev, nixpkgsRev string, pkgs []string) bool {
	if a.Error != "" || a.Rev != rev || a.NixpkgsRev != nixpkgsRev {
		return false
	}
	for _, p := range pkgs {
		if _, ok := a.Versions[p]; !ok {
			return false
		}
	}
	return true
}

// versionsExpr is the Nix function nix eval applies to the stack's
// nixosSystem: it returns each package's version, or null, and each
// container's image under "image:<name>".
func versionsExpr(pkgs []string) string {
	names := make([]string, len(pkgs))
	for i, p := range pkgs {
		names[i] = strconv.Quote(p)
	}
	return `sys: let
  lib = sys.pkgs.lib;
  get = path: let
    names = lib.splitString "." path;
    fromConfig = builtins.head names == "config";
    root = if fromConfig then sys.config else sys.pkgs;
    rest = if fromConfig then builtins.tail names else names;
    r = builtins.tryEval (let
      v = lib.attrByPath rest null root;
      ver = if !(builtins.isAttrs v) then null
        else if (v.version or "") != "" then v.version
        else if v ? name then (builtins.parseDrvName v.name).version
        else null;
    in if builtins.isString ver && ver != "" then ver else null);
  in if r.success then r.value else null;
  images = let
    all = lib.mapAttrs (n: c: c.image) (sys.config.virtualisation.oci-containers.containers or { });
    r = builtins.tryEval (builtins.deepSeq all all);
  in if r.success then lib.mapAttrs' (n: v: lib.nameValuePair ("` + imageKey + `" + n) v) r.value else { };
in images // builtins.listToAttrs (map (n: { name = n; value = get n; }) [ ` + strings.Join(names, " ") + ` ])`
}

// evalStackVersions evaluates r's system as the build would with the stack
// commit at url (manifest m) and the nixpkgs commit nixpkgsRev, and reads
// the version of each package of pkgs. Its wrapper is written beside the
// build's, so a build is never disturbed. Import from derivation is off: an
// evaluation that would have to build fails instead.
func (s *Service) evalStackVersions(ctx context.Context, r store.Stack, url, nixpkgsRev string, m Manifest, pkgs []string) (map[string]string, error) {
	if s.host.BuildsDir == "" {
		return nil, errors.New("no directory for stack builds is configured")
	}
	for _, p := range pkgs {
		if !packageRE.MatchString(p) {
			return nil, fmt.Errorf("%q is not an attribute path", p)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, appEvalTimeout)
	defer cancel()
	ref, err := s.buildRef(ctx, url)
	if err != nil {
		return nil, err
	}
	host, _, err := s.hostModule(r.Name, m)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.host.BuildsDir, ".versions", r.Name)
	w := Wrapper{Name: r.Name, Ref: ref, NixpkgsRev: nixpkgsRev, TimeZone: s.timeZone(), Host: host}
	env := s.nixEnvFor(r.SshKey)
	if err := w.Write(ctx, s.r, dir, env); err != nil {
		return nil, err
	}
	c := ietsNix("eval", "--json", "--option", "allow-import-from-derivation", "false",
		"--apply", versionsExpr(pkgs), "--", "path:"+dir+"#nixosConfigurations.stack")
	c.Env = env
	res, err := runIets(ctx, s.r, c)
	if err != nil {
		return nil, err
	}
	var got map[string]*string
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		return nil, errors.New("unreadable nix output")
	}
	out := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		out[p] = ""
		if v := got[p]; v != nil {
			out[p] = *v
		}
	}
	for k, v := range got {
		if strings.HasPrefix(k, imageKey) && v != nil {
			out[k] = *v
		}
	}
	return out, nil
}

// readStackVersions is one evaluation as it is stored: its versions, or
// the error, counted on from prev when that failed for the same commits.
// A package without a version is a failure too, unless running: a running
// generation may predate the package its stack names now, and is stored
// without that version. Evaluations run one at a time.
func (s *Service) readStackVersions(ctx context.Context, r store.Stack, prev appVersions, rev, url, nixpkgsRev string, m Manifest, pkgs []string, running bool) appVersions {
	s.evalMu.Lock()
	defer s.evalMu.Unlock()
	start := s.now()
	a := appVersions{Rev: rev, NixpkgsRev: nixpkgsRev, Versions: map[string]string{}}
	v, err := s.evalAppVersions(ctx, r, url, nixpkgsRev, m, pkgs)
	if err == nil && !running {
		for _, p := range pkgs {
			if v[p] == "" {
				err = fmt.Errorf("%s has no version", p)
				break
			}
		}
	}
	if err != nil {
		a.Error, a.Failures = err.Error(), 1
		if prev.Error != "" && prev.Rev == rev && prev.NixpkgsRev == nixpkgsRev {
			a.Failures = prev.Failures + 1
		}
		s.log.Warn("stack app versions not read", "stack", r.Name, "rev", short(rev), "nixpkgs", short(nixpkgsRev),
			"failures", a.Failures, "error", err)
		return a
	}
	for _, p := range pkgs {
		a.Versions[p] = v[p]
	}
	a.Images, a.ImagesRead = map[string]imageVersion{}, true
	for k, img := range v {
		if name, ok := strings.CutPrefix(k, imageKey); ok && img != "" {
			a.Images[name] = imageVersion{Image: img}
		}
	}
	s.log.Info("stack app versions read", "stack", r.Name, "nixpkgs", short(nixpkgsRev), "versions", a.Versions, "took", s.now().Sub(start))
	return a
}

// refreshAppVersions reads what the running generation runs, once per
// generation: the named apps' versions and its containers' images, whose
// versions are then asked of their registries. For a stack that names its
// apps it also reads the versions an update would build now. Each pair of
// commits is read until it is read once; a failed read, or a failed ask of
// a registry, is tried again at the next check.
func (s *Service) refreshAppVersions(ctx context.Context, name string) {
	r, err := s.row(ctx, name)
	if err != nil {
		return
	}
	m, ok, err := s.approvedManifest(r)
	if err != nil || !ok {
		return
	}
	pkgs := m.appPackages()
	g, err := s.generation(ctx, r)
	if err != nil || g == nil {
		return // nothing runs
	}
	if g.NixpkgsRev != "" {
		a := readAppVersions(g.AppVersions)
		changed := false
		if !a.covers(g.Rev, g.NixpkgsRev, pkgs) || !a.ImagesRead {
			if gm, err := s.genManifest(g); err == nil {
				a, changed = s.readStackVersions(ctx, r, a, g.Rev, g.Url, g.NixpkgsRev, gm, pkgs, true), true
			}
		}
		if s.resolveImages(ctx, &a) || changed {
			s.storeGenerationVersions(ctx, *g, a)
		}
	}
	if len(pkgs) == 0 || r.NixpkgsRev == "" {
		if r.AppVersions != "" {
			_ = s.st.Queries().SetStackAppVersions(ctx, store.SetStackAppVersionsParams{Name: name, AppVersions: ""})
		}
		return
	}
	prev := readAppVersions(r.AppVersions)
	if !pendingNixpkgs(r, *g) || prev.covers(r.ApprovedRev, r.NixpkgsRev, pkgs) {
		return
	}
	a := s.readStackVersions(ctx, r, prev, r.ApprovedRev, r.ApprovedUrl, r.NixpkgsRev, m, pkgs, false)
	if err := s.st.Queries().SetStackAppVersions(ctx, store.SetStackAppVersionsParams{Name: name, AppVersions: a.encode()}); err != nil {
		s.log.Warn("stack app versions not stored", "stack", name, "error", err)
	}
}

// pendingNixpkgs reports whether an update of r would build with another
// nixpkgs commit than its running generation g.
func pendingNixpkgs(r store.Stack, g store.StackGeneration) bool {
	return r.NixpkgsRev != "" && g.NixpkgsRev != r.NixpkgsRev
}

func (s *Service) storeGenerationVersions(ctx context.Context, g store.StackGeneration, a appVersions) {
	if err := s.st.Queries().SetStackGenerationAppVersions(ctx, store.SetStackGenerationAppVersionsParams{
		Stack: g.Stack, ID: g.ID, AppVersions: a.encode(),
	}); err != nil {
		s.log.Warn("generation app versions not stored", "stack", g.Stack, "generation", g.ID, "error", err)
	}
}

// builtAppVersions gives a new generation g of r the versions the update
// check read for the same commits; one it has none for gets them at the
// next scheduled check.
func (s *Service) builtAppVersions(ctx context.Context, r store.Stack, g store.StackGeneration, pkgs []string) {
	if a := readAppVersions(r.AppVersions); len(pkgs) > 0 && a.covers(g.Rev, g.NixpkgsRev, pkgs) {
		s.storeGenerationVersions(ctx, g, a)
	}
}

// appCompare is how far the named apps' versions of an update can be told.
type appCompare int

const (
	// appUnknown: no app is named: a moved nixpkgs is a package update.
	appUnknown appCompare = iota
	// appPending: apps are named and the versions of the waiting commits
	// are not read yet, or the last read failed; the next scheduled check
	// reads them.
	appPending
	// appKnown: every named app's version is known on both sides.
	appKnown
)

// appChanges compares the named apps' versions an update of r would build
// with those of its running generation g.
func appChanges(r store.Stack, g store.StackGeneration) ([]StackAppUpdate, appCompare) {
	if r.ApprovedRev == "" {
		return nil, appUnknown
	}
	m, err := readStored(r.ApprovedManifest, r.ApprovedMinVersion, "", "")
	if err != nil {
		return nil, appUnknown
	}
	if m.AppsPinned {
		// Its apps come from its own definition: nixpkgs brings only
		// dependencies.
		return nil, appKnown
	}
	pkgs := m.appPackages()
	if len(pkgs) == 0 {
		return nil, appUnknown
	}
	now, then := readAppVersions(r.AppVersions), readAppVersions(g.AppVersions)
	if !now.covers(r.ApprovedRev, r.NixpkgsRev, pkgs) || !then.covers(g.Rev, g.NixpkgsRev, pkgs) {
		return nil, appPending
	}
	var changes []StackAppUpdate
	for _, p := range pkgs {
		from, to := then.Versions[p], now.Versions[p]
		if from == "" {
			// What runs predates the package: nothing to compare with.
			return nil, appUnknown
		}
		if from != to {
			changes = append(changes, StackAppUpdate{Package: p, From: from, To: to})
		}
	}
	return changes, appKnown
}

// appCheckFails reports whether reading the versions for r's waiting
// update or for its running generation g failed appFailLimit checks in a
// row.
func appCheckFails(r store.Stack, g store.StackGeneration) bool {
	return readAppVersions(r.AppVersions).failing(r.ApprovedRev, r.NixpkgsRev) ||
		readAppVersions(g.AppVersions).failing(g.Rev, g.NixpkgsRev)
}

// appChangeText is changes as the operator reads them, by app name, such as
// "mealie 3.31 → 3.32".
func appChangeText(changes []StackAppUpdate) string {
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = fmt.Sprintf("%s %s → %s", AppName(c.Package), c.From, c.To)
	}
	return strings.Join(parts, ", ")
}

// appVersionsView is g's app versions for the API; nil when none are known.
func appVersionsView(g store.StackGeneration) map[string]string {
	a := readAppVersions(g.AppVersions)
	if a.Rev != g.Rev || a.NixpkgsRev != g.NixpkgsRev || a.Error != "" || len(a.Versions) == 0 {
		return nil
	}
	return a.Versions
}

// appFailReason is the error of the failing read for r or g.
func appFailReason(r store.Stack, g store.StackGeneration) string {
	if a := readAppVersions(r.AppVersions); a.failing(r.ApprovedRev, r.NixpkgsRev) {
		return a.Error
	}
	return readAppVersions(g.AppVersions).Error
}

// runningAppVersions is what g runs, for the API: its named packages in
// name order, then its containers', each with a version and its manifest unit
// when known.
func runningAppVersions(g store.StackGeneration, m Manifest) []StackAppVersion {
	a := readAppVersions(g.AppVersions)
	out := []StackAppVersion{}
	if a.Rev != g.Rev || a.NixpkgsRev != g.NixpkgsRev {
		return out
	}
	pkgUnit := make(map[string]string, len(m.Services))
	svcUnits := make(map[string]string, len(m.Services))
	for _, svc := range m.Services {
		if svc.Package != "" {
			if _, exists := pkgUnit[svc.Package]; !exists {
				pkgUnit[svc.Package] = svc.Unit
			}
		}
		if svc.Unit != "" {
			svcUnits[svc.Unit] = svc.Unit
			for _, u := range svc.Units {
				svcUnits[u] = svc.Unit
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(a.Versions)) {
		if v := a.Versions[p]; v != "" {
			out = append(out, StackAppVersion{Name: AppName(p), Version: v, Unit: pkgUnit[p]})
		}
	}
	for _, n := range slices.Sorted(maps.Keys(a.Images)) {
		if iv := a.Images[n]; iv.Version != "" {
			var unit string
			for _, cand := range []string{"podman-" + n + ".service", "docker-" + n + ".service", n + ".service"} {
				if u, ok := svcUnits[cand]; ok {
					unit = u
					break
				}
			}
			out = append(out, StackAppVersion{Name: n, Version: iv.Version, Image: iv.Image, Unit: unit})
		}
	}
	return out
}

// AppName is the app a package path names, for display: the service of an
// option path (config.services.mealie.package is mealie), the option set that
// holds another one's package (config.programs.example.package is example),
// else the last name (python3Packages.example is example). The dashboard's
// appName (lib/stacks.ts) follows the same rule.
func AppName(path string) string {
	parts := strings.Split(path, ".")
	n := len(parts)
	if n > 2 && parts[0] == "config" {
		if parts[1] == "services" {
			return parts[2]
		}
		if parts[n-1] == "package" {
			return parts[n-2]
		}
	}
	return parts[n-1]
}
