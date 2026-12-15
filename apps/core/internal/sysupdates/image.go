package sysupdates

// The host's updates. The host image (root and UKI, A/B with boot counting)
// and the homelab-core system extension are both updated by
// systemd-sysupdate from the host's own update folder. A release is
// downloaded into it (KindDownload, fetch.go), or the host builds main
// itself (KindBuild runs image/build.sh). The operations run in a transient
// unit (deploy.go), since a core update restarts the daemon.
//
// The update folder is root's and local, so sysupdate reads it with
// --verify=no: a download checks the release's signed SHA256SUMS before it
// stages anything.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/source"
)

// The kinds of update operation.
const (
	KindBuild       = "build"
	KindCoreUpdate  = "core-update"
	KindImageUpdate = "image-update"
	// KindInstall installs what is staged, in order: the image into the
	// free slot, the core extension, then the reboot choice.
	KindInstall = "install"
)

// Where the image host keeps its updates; variables for tests.
var (
	imageUpdates  = "/var/lib/homelab/updates"
	imageBuildDir = "/var/cache/homelab-image"
	imageESPs     = []string{"/boot/EFI/Linux", "/efi/EFI/Linux"}
	coreExtDir    = "/var/lib/extensions.d"
	coreExtLink   = "/var/lib/extensions/homelab-core.raw"
	osRelease     = "/etc/os-release"
	sysupdateBin  = "/usr/lib/systemd/systemd-sysupdate"
	githubTokens  = []string{"/var/lib/homelab/github-token", "/run/secrets/nix/GITHUB_TOKEN"}
	// coreMinImageBin prints the oldest image version a core extension
	// runs on, or with --level the lowest image level; an image from before
	// the rule has no such program. A core
	// that did not start is listed in coreFailedFile, and no boot uses it
	// again by itself (the image's usr/lib/homelab/core-at-boot).
	coreMinImageBin = "/usr/lib/homelab/core-min-image"
	coreFailedFile  = "/var/lib/homelab/core-failed"
	imageKeep       = 2
	imageBuildTime  = 2 * time.Hour
)

// buildJobsEnv in the daemon's environment file sets how many Nix builds a
// build of main runs at once: a number, or "auto" for one per CPU. Unset,
// it is one, since the host keeps its stacks running meanwhile.
const buildJobsEnv = "HOMELAB_BUILD_JOBS"

var buildJobsRE = regexp.MustCompile(`^(auto|[1-9][0-9]*)$`)

// buildJobs is the Nix build jobs a build of main runs with.
func buildJobs() string {
	j := strings.TrimSpace(os.Getenv(buildJobsEnv))
	if j == "" {
		return "1"
	}
	if !buildJobsRE.MatchString(j) {
		log.Warn("ignoring a bad build job count; building one at a time", "env", buildJobsEnv, "value", j)
		return "1"
	}
	return j
}

// Errors of the image operations.
var (
	ErrNotImageHost = errors.New("this host does not run the homelab-ngx OS Image, so host updates are unavailable")
	ErrBadReboot    = errors.New(`reboot: "" (later), "now" or a time today such as 03:30`)
)

var rebootAtRE = regexp.MustCompile(`^([01]?\d|2[0-3]):[0-5]\d$`)

// ImageVersion is one installed version of the host image.
type ImageVersion struct {
	Version string `json:"version"`
	// State: booted (running now), good (booted fine before), pending (not
	// booted yet; the next reboot tries it), bad (failed every try).
	State     string `json:"state" enum:"booted,good,pending,bad"`
	TriesLeft int    `json:"tries_left,omitempty" doc:"Boots a pending version still gets before it counts as bad."`
}

// VersionState is the verified state of one OS Image or Live Extension version.
type VersionState string

const (
	VersionActive         VersionState = "active"
	VersionStaged         VersionState = "staged"
	VersionPendingReboot  VersionState = "pending_reboot"
	VersionPendingRestart VersionState = "pending_restart"
	VersionFallback       VersionState = "fallback"
	VersionFailed         VersionState = "failed"
	VersionUnknown        VersionState = "unknown"
)

// ComponentVersion describes one OS Image or Live Extension version and its
// verified state.
type ComponentVersion struct {
	Version   string       `json:"version"`
	State     VersionState `json:"state" enum:"active,staged,pending_reboot,pending_restart,fallback,failed,unknown"`
	TriesLeft int          `json:"tries_left,omitempty" doc:"Remaining boot tries for a pending_reboot OS Image version."`
}

// CoreExtension is the homelab-core system extension's versions.
type CoreExtension struct {
	Active    string   `json:"active" doc:"The selected Live Extension version on disk; empty when none is installed."`
	Running   string   `json:"running,omitempty" doc:"The verified Live Extension version running in this daemon process."`
	Installed []string `json:"installed"`
	Available []string `json:"available" doc:"Staged in the update directory, newer than the active Live Extension version."`
	// PendingRestart is set when a different Live Extension version is selected
	// on disk and takes effect after System Services restart.
	PendingRestart string `json:"pending_restart,omitempty" doc:"Live Extension version waiting for System Services restart."`
	// PendingReboot is set when Live Extension activation is deferred until the
	// host boots the pending OS Image (for example because it requires that OS
	// Image or an immediate reboot was requested).
	PendingReboot string   `json:"pending_reboot,omitempty" doc:"Live Extension version whose activation is deferred until the host reboots into the pending OS Image."`
	Failed        []string `json:"failed,omitempty" doc:"Live Extension versions marked failed after not passing health checks."`
	// FellBackFrom: the boot check put the core before back (boot.go).
	FellBackFrom string             `json:"fell_back_from,omitempty" doc:"A Live Extension version that failed to start at boot; the host fell back to the previous version."`
	Versions     []ComponentVersion `json:"versions,omitempty" doc:"Verified Live Extension versions and states: active, staged, pending_reboot, pending_restart, fallback, failed, or unknown. An extension deferred to boot is pending_reboot."`
}

// ImageStatus is where the image host stands.
type ImageStatus struct {
	Booted    string             `json:"booted" doc:"The active OS Image version."`
	Installed []ImageVersion     `json:"installed" doc:"Installed OS Image versions in the boot menu, newest first."`
	Available []string           `json:"available" doc:"OS Image versions staged in the update directory, newer than every installed one."`
	Versions  []ComponentVersion `json:"versions,omitempty" doc:"Verified OS Image versions and states: active, staged, pending_reboot, fallback, failed, or unknown. Kept separate from the published Release."`
	// PendingReboot: a newer version is installed and boots next.
	PendingReboot bool `json:"pending_reboot"`
	// FellBackFrom is a newer version that failed its tries, so the host is
	// back on the one before.
	FellBackFrom string `json:"fell_back_from,omitempty"`
	Default      string `json:"default,omitempty" doc:"The OS Image version set to boot by default with bootImage; empty: the newest version that is not bad."`
	Oneshot      string `json:"oneshot,omitempty" doc:"The OS Image version set to boot once, at the next reboot."`
	BootCheck    string `json:"boot_check,omitempty" doc:"Why this boot did not pass its check; empty when it did. The host stays up on a version that was good before."`
	// AutoInstallAt: see SetAutoInstall.
	AutoInstallAt string        `json:"auto_install_at,omitempty" doc:"The time of day (HH:MM, the host's time zone) a downloaded Release installs automatically, with a reboot for a new OS Image; empty: only when requested."`
	Core          CoreExtension `json:"core"`
	Source        string        `json:"source" doc:"What a build fetches: the repository the OS Image and Live Extension are built from."`
	Release       ReleaseCheck  `json:"release" doc:"The last check against the release server."`
}

// SetImage says the host runs the homelab image.
func (m *Module) SetImage(on bool) { m.image = on }

// IsImage reports whether the host is an image host.
func (m *Module) IsImage() bool { return m.image }

var ukiRE = regexp.MustCompile(`^homelab_([^+]+?)(?:\+(\d+)(?:-(\d+))?)?\.efi$`)

// parseUKIs reads the image versions in the boot menu from their UKI file
// names (systemd-boot's boot counting: name+LEFT-DONE.efi), newest first.
func parseUKIs(names []string, booted string) []ImageVersion {
	var out []ImageVersion
	for _, n := range names {
		m := ukiRE.FindStringSubmatch(n)
		if m == nil {
			continue
		}
		v := ImageVersion{Version: m[1], State: "good"}
		if m[2] != "" {
			left, _ := strconv.Atoi(m[2])
			v.TriesLeft = left
			v.State = "pending"
			if left == 0 {
				v.State = "bad"
			}
		}
		if v.Version == booted {
			v.State, v.TriesLeft = "booted", 0
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b ImageVersion) int { return compareVersions(b.Version, a.Version) })
	return out
}

// versionsIn lists the versions of the files in dir that re matches (one
// group: the version), newest first.
func versionsIn(dir string, re *regexp.Regexp) []string {
	entries, _ := os.ReadDir(dir)
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if m := re.FindStringSubmatch(e.Name()); m != nil && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	slices.SortFunc(out, func(a, b string) int { return compareVersions(b, a) })
	return out
}

var (
	stagedImageRE = regexp.MustCompile(`^homelab_([^+]+)\.efi$`)
	coreFileRE    = regexp.MustCompile(`^homelab-core_(.+)\.raw$`)
	// stagedFileRE is any of a staged version's files: its UKI, root and
	// root verity.
	stagedFileRE = regexp.MustCompile(`^homelab_(.+)\.(?:efi|root(?:-verity)?\.[0-9a-fA-F-]+\.raw)$`)
)

// BootedImage is the version of the image the host booted (IMAGE_VERSION in
// /etc/os-release), or "" on a host that is not an image.
func BootedImage() string {
	return bootedVersion()
}

func bootedVersion() string {
	b, _ := os.ReadFile(osRelease)
	m := regexp.MustCompile(`(?m)^IMAGE_VERSION="?([^"\n]+)"?$`).FindSubmatch(b)
	if m == nil {
		return ""
	}
	return string(m[1])
}

func ukiNames() []string {
	for _, d := range imageESPs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	return nil
}

func activeCore() string {
	t, err := os.Readlink(coreExtLink)
	if err != nil {
		return ""
	}
	if m := coreFileRE.FindStringSubmatch(filepath.Base(t)); m != nil {
		return m[1]
	}
	return ""
}

func newer(list []string, than string) []string {
	out := []string{}
	for _, v := range list {
		if than == "" || compareVersions(v, than) > 0 {
			out = append(out, v)
		}
	}
	return out
}

// ImageStatus reads the image host's versions from its files.
func (m *Module) ImageStatus(ctx context.Context) (ImageStatus, error) {
	if !m.image {
		return ImageStatus{}, ErrNotImageHost
	}
	st := ImageStatus{Booted: bootedVersion(), Source: m.dep.Source, Release: m.Release()}
	st.Installed = parseUKIs(ukiNames(), st.Booted)
	if st.Installed == nil {
		st.Installed = []ImageVersion{}
	}
	newest := st.Booted
	for _, v := range st.Installed {
		if compareVersions(v.Version, newest) > 0 {
			newest = v.Version
		}
		if compareVersions(v.Version, st.Booted) > 0 {
			switch v.State {
			case "pending", "good":
				st.PendingReboot = true
			case "bad":
				if st.FellBackFrom == "" {
					st.FellBackFrom = v.Version
				}
			}
		}
	}
	st.Available = newer(versionsIn(imageUpdates, stagedImageRE), newest)
	st.Core.Active = activeCore()
	st.Core.Installed = versionsIn(coreExtDir, coreFileRE)
	if st.Core.Installed == nil {
		st.Core.Installed = []string{}
	}
	top := st.Core.Active
	if len(st.Core.Installed) > 0 && compareVersions(st.Core.Installed[0], top) > 0 {
		top = st.Core.Installed[0]
	}
	st.Core.Available = newer(versionsIn(filepath.Join(imageUpdates, "core"), coreFileRE), top)
	st.Default, st.Oneshot = entryVersion(loaderVar("LoaderEntryDefault")), entryVersion(loaderVar("LoaderEntryOneShot"))
	st.BootCheck = bootCheckFailure()
	if fb, ok := coreFellBack(); ok {
		st.Core.FellBackFrom = fb.From
	}
	st.AutoInstallAt = m.autoInstallAt()
	m.populateComponentVersions(ctx, &st)
	return st, nil
}

// StartBuild starts a build from main, skipping if HEAD is already on this
// host unless force is true.
func (m *Module) StartBuild(ctx context.Context, force bool) (CoreDeploy, error) {
	if !m.image {
		return CoreDeploy{}, ErrNotImageHost
	}
	if m.dep.Source == "" {
		return CoreDeploy{}, ErrDeployNotSet
	}
	if m.jobsService() != nil {
		return m.enqueueDeployJob(ctx, KindBuild, "", "", force, nil, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
	}
	var extra []string
	if force {
		extra = append(extra, "--force")
	}
	return m.start(ctx, KindBuild, extra...)
}

// StartImage starts a build, a core update, an image update or an install
// of everything staged. reboot is for a new image: "" leaves the new version
// for the next reboot, "now" reboots at once, "HH:MM" at that time.
func (m *Module) StartImage(ctx context.Context, kind, reboot string) (CoreDeploy, error) {
	return m.StartImageWithOptions(ctx, kind, reboot, nil)
}

// StartImageWithOptions starts a host update operation, optionally controlling
// whether Live Extension and combined updates wait for active jobs to finish.
func (m *Module) StartImageWithOptions(ctx context.Context, kind, reboot string, waitForJobs *bool) (CoreDeploy, error) {
	if !m.image {
		return CoreDeploy{}, ErrNotImageHost
	}
	if kind == KindBuild && m.dep.Source == "" {
		return CoreDeploy{}, ErrDeployNotSet
	}
	if reboot != "" && ((kind != KindImageUpdate && kind != KindInstall) || (reboot != "now" && !rebootAtRE.MatchString(reboot))) {
		return CoreDeploy{}, ErrBadReboot
	}
	if m.jobsService() != nil {
		return m.enqueueDeployJob(ctx, kind, reboot, "", false, waitForJobs, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
	}
	return m.start(ctx, kind, "--reboot", reboot)
}

// ── the work, in the transient unit ──────────────────────────────────────

func (x *deployRun) work(ctx context.Context) (result, reason string) {
	switch x.o.Kind {
	case KindBuild:
		return x.build(ctx)
	case KindCoreUpdate:
		return x.coreUpdate(ctx)
	case KindImageUpdate:
		return x.imageUpdate(ctx)
	case KindInstall:
		return x.install(ctx)
	case KindDownload:
		return x.download(ctx)
	}
	return DeployFailed, "unknown kind " + x.o.Kind
}

// gitEnv authenticates a fetch from GitHub with the host's token, when it
// has one, without putting it on a command line.
func gitEnv() []string {
	for _, p := range githubTokens {
		b, err := os.ReadFile(p)
		if tok := strings.TrimSpace(string(b)); err == nil && tok != "" {
			auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
			return []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader",
				"GIT_CONFIG_VALUE_0=Authorization: Basic " + auth, "GIT_TERMINAL_PROMPT=0"}
		}
	}
	return []string{"GIT_TERMINAL_PROMPT=0"}
}

func (x *deployRun) cmd(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out strings.Builder
	_, err := x.r.Run(cctx, cmdrunner.Cmd{Module: "sysupdates", Name: name, Args: args, Env: env,
		OnLine: func(_, line string) { out.WriteString(line + "\n"); x.logLine(line) }})
	return out.String(), err
}

// build fetches main and builds the image and the core extension from it
// into the update folder.
func (x *deployRun) build(ctx context.Context) (string, string) {
	x.step(StepFetch)
	from, err := source.Parse(x.o.Source)
	if err != nil {
		return DeployFailed, err.Error()
	}
	if from.Dir() != "" {
		return DeployFailed, "the OS Image is built from the root of its repository; the source names directory " + from.Dir()
	}
	// The build fetches the repo's HEAD, whatever branch the source names.
	url, _, local := from.Remote()
	if local != "" {
		url = local
	}
	src := filepath.Join(imageBuildDir, "src")
	if _, err := os.Stat(filepath.Join(src, ".git")); err != nil {
		_ = os.RemoveAll(src)
		if err := os.MkdirAll(src, 0o755); err != nil {
			return DeployFailed, err.Error()
		}
		if _, err := x.cmd(ctx, time.Minute, nil, "git", "init", "-q", src); err != nil {
			return DeployFailed, err.Error()
		}
	}
	// The release tags come along: build.sh versions a build of main above
	// the newest release.
	if _, err := x.cmd(ctx, 10*time.Minute, gitEnv(), "git", "-C", src, "fetch", "-q", "--depth", "1", "--tags", url, "HEAD"); err != nil {
		return DeployFailed, "main could not be fetched: " + err.Error()
	}
	if _, err := x.cmd(ctx, time.Minute, nil, "git", "-C", src, "reset", "--hard", "-q", "FETCH_HEAD"); err != nil {
		return DeployFailed, err.Error()
	}
	rev, _ := x.cmd(ctx, time.Minute, nil, "git", "-C", src, "rev-parse", "HEAD")
	x.d.Rev = strings.TrimSpace(rev)

	if !x.o.Force {
		if ver, ok := x.buildAlreadyOnHost(ctx, src, x.d.Rev); ok {
			x.d.Version = ver
			short := x.d.Rev
			if len(short) > 7 {
				short = short[:7]
			}
			x.unchanged("Already up to date with main (" + short + ")")
			return DeployHealthy, ""
		}
	}

	x.step(StepBuild)
	out := filepath.Join(imageBuildDir, "out")
	_ = os.RemoveAll(out)
	// Run through its shebang: cmdrunner refuses a shell as the command.
	// HOMELAB_IMAGE_UPDATE: only what an update needs, no installer image,
	// and mkosi reuses the OS tree of the build before.
	if _, err := x.cmd(ctx, imageBuildTime, []string{"HOMELAB_IMAGE_CACHE=" + imageBuildDir, "HOMELAB_IMAGE_OUT=" + out,
		buildJobsEnv + "=" + buildJobs(), "HOMELAB_IMAGE_UPDATE=1"},
		filepath.Join(src, "image", "build.sh")); err != nil {
		return DeployBuildFailed, "the build failed: " + err.Error()
	}

	x.step(StepPrepare)
	versions := versionsIn(out, stagedImageRE)
	if len(versions) == 0 {
		return DeployBuildFailed, "the build made no image"
	}
	v := versions[0]
	x.d.Version = v
	if err := stage(out, v); err != nil {
		return DeployFailed, "staging the update: " + err.Error()
	}
	_ = os.RemoveAll(out)
	x.phase("Built " + v)
	return DeployHealthy, ""
}

var semverTagRE = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)$`)

// buildAlreadyOnHost reports whether main's HEAD is already running,
// installed, or staged on this host, so Build from main skips unnecessary work.
func (x *deployRun) buildAlreadyOnHost(ctx context.Context, src, rev string) (string, bool) {
	if rev == "" {
		return "", false
	}
	// 1. A previous healthy build of this exact commit is still present on the host.
	for _, d := range x.st.load() {
		if d.Kind == KindBuild && d.Result == DeployHealthy && d.Rev == rev && d.Version != "" && hasLocalVersion(d.Version) {
			return d.Version, true
		}
	}
	// 2. HEAD carries an exact release tag (vX.Y.Z) that is already on the host.
	if out, err := x.cmd(ctx, time.Minute, nil, "git", "-C", src, "tag", "--points-at", "HEAD"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if m := semverTagRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil && !wantsRelease(m[1], m[1]) {
				return m[1], true
			}
		}
	}
	// 3. The version build.sh would produce (<newest vX.Y.Z tag>.<UTC commit time>)
	// is no newer than what the host already runs, has installed, or has staged.
	if v := plannedBuildVersion(ctx, x, src); v != "" && !wantsRelease(v, v) {
		return v, true
	}
	return "", false
}

// hasLocalVersion reports whether v is booted, installed, or staged on the host.
func hasLocalVersion(v string) bool {
	if bootedVersion() == v || activeCore() == v {
		return true
	}
	for _, iv := range parseUKIs(ukiNames(), bootedVersion()) {
		if iv.Version == v {
			return true
		}
	}
	if slices.Contains(versionsIn(imageUpdates, stagedImageRE), v) {
		return true
	}
	if slices.Contains(versionsIn(coreExtDir, coreFileRE), v) {
		return true
	}
	return slices.Contains(versionsIn(filepath.Join(imageUpdates, "core"), coreFileRE), v)
}

// plannedBuildVersion mirrors image/build.sh's default VERSION calculation:
// <newest release tag (or 0.0)>.<HEAD commit time in UTC YYYYMMDDHHMM>.
func plannedBuildVersion(ctx context.Context, x *deployRun, src string) string {
	stampOut, err := x.cmd(ctx, time.Minute, []string{"TZ=UTC"}, "git", "-C", src, "log", "-1", "--format=%cd", "--date=format-local:%Y%m%d%H%M")
	if err != nil {
		return ""
	}
	stamp := strings.TrimSpace(stampOut)
	if len(stamp) != 12 {
		return ""
	}
	base := "0.0"
	if tagsOut, err := x.cmd(ctx, time.Minute, nil, "git", "-C", src, "tag", "-l", "--sort=-v:refname"); err == nil {
		for _, line := range strings.Split(tagsOut, "\n") {
			if m := semverTagRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				base = m[1]
				break
			}
		}
	}
	return base + "." + stamp
}

// stage moves version v's UKI, root slot and core extension from out into
// the update folder and keeps the newest imageKeep of each. The build's out
// is on /var with the update folder, so the files are renamed, not copied.
func stage(out, v string) error { return stageWith(out, v, v, moveFile) }

// stageWith stages image version image (its UKI, root and verity) and core
// version core from out, with put moving each file into place. Either may
// be "": a release whose image the host has stages only its core, and one
// whose core the host has only its image.
func stageWith(out, image, core string, put func(from, to string) error) error {
	coreDir := filepath.Join(imageUpdates, "core")
	if err := os.MkdirAll(coreDir, 0o755); err != nil {
		return err
	}
	if image != "" {
		files, _ := filepath.Glob(filepath.Join(out, "homelab_"+image+".root*.raw"))
		files = append(files, filepath.Join(out, "homelab_"+image+".efi"))
		for _, f := range files {
			if err := put(f, filepath.Join(imageUpdates, filepath.Base(f))); err != nil {
				return err
			}
		}
	}
	if core != "" {
		if err := put(filepath.Join(out, "core", "homelab-core_"+core+".raw"), filepath.Join(coreDir, "homelab-core_"+core+".raw")); err != nil {
			return err
		}
	}
	prune(imageUpdates, stagedImageRE, stagedFileRE)
	prune(coreDir, coreFileRE, coreFileRE)
	return nil
}

// prune removes all but the newest imageKeep versions in dir: the files
// that files matches with an old version as its group. A version is matched
// whole, not as a prefix: 0.1.0's files are not 0.1.0.202611190130's.
func prune(dir string, re, files *regexp.Regexp) {
	vs := versionsIn(dir, re)
	if len(vs) <= imageKeep {
		return
	}
	old := map[string]bool{}
	for _, v := range vs[imageKeep:] {
		old[v] = true
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if m := files.FindStringSubmatch(e.Name()); m != nil && old[m[1]] {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// copyFile copies through a temporary file, so sysupdate never sees half of
// one; a root slot is gigabytes, so it streams.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, to)
}

// moveFile renames, and copies when from is on another file system.
func moveFile(from, to string) error {
	if err := os.Rename(from, to); err == nil {
		return nil
	}
	if err := copyFile(from, to); err != nil {
		return err
	}
	return os.Remove(from)
}

// coreNeed is what a staged core needs of the image and the booted image
// does not have: a level on an image with one, a version on an image from
// before the level.
type coreNeed struct {
	core  string
	level int
	image string
}

func (n coreNeed) String() string {
	if n.image != "" {
		return fmt.Sprintf("Live Extension %s requires OS Image %s or newer", n.core, n.image)
	}
	return fmt.Sprintf("Live Extension %s requires OS Image level %d or higher", n.core, n.level)
}

// metBy reports whether the newer image version, just installed, takes
// the core. A level is met by the image of the core's own release: a core
// and its image are built from one tree, and its minimum is at most the
// level there (nix/pkgs/core-extension.nix). The image's first boot checks
// it again (core-at-boot).
func (n coreNeed) metBy(image string) bool {
	if n.image != "" {
		return compareVersions(n.image, image) <= 0
	}
	return true
}

var imageLevelRE = regexp.MustCompile(`(?m)^HOMELAB_IMAGE_LEVEL="?([0-9]+)"?$`)

// imageLevel is the booted image's level (HOMELAB_IMAGE_LEVEL in
// os-release); ok is false for an image from before the level.
func imageLevel() (level int, ok bool) {
	b, _ := os.ReadFile(osRelease)
	m := imageLevelRE.FindSubmatch(b)
	if m == nil {
		return 0, false
	}
	level, err := strconv.Atoi(string(m[1]))
	return level, err == nil
}

// coreWaits says what the newest staged core needs of the image, when it is
// newer than the active one and the booted image does not meet it; the
// zero coreNeed when the staged core can be used now. An image without
// coreMinImageBin knows no minimum, and a core is tried on it as before.
func (x *deployRun) coreWaits(ctx context.Context) coreNeed {
	staged := versionsIn(filepath.Join(imageUpdates, "core"), coreFileRE)
	if len(staged) == 0 || compareVersions(staged[0], activeCore()) <= 0 {
		return coreNeed{}
	}
	if _, err := os.Stat(coreMinImageBin); err != nil {
		return coreNeed{}
	}
	file := filepath.Join(imageUpdates, "core", "homelab-core_"+staged[0]+".raw")
	minimum := func(args ...string) string {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		res, err := x.r.Run(cctx, cmdrunner.Cmd{Module: "sysupdates", Name: coreMinImageBin, Args: append(args, file)})
		if err != nil {
			return ""
		}
		return strings.TrimSpace(res.Stdout)
	}
	// An image with a level reads only the core's level: a version cannot
	// name an image that is not released yet, and a build of main is named
	// below the next release.
	if level, ok := imageLevel(); ok {
		need, err := strconv.Atoi(minimum("--level"))
		if err != nil || need <= level {
			return coreNeed{}
		}
		return coreNeed{core: staged[0], level: need}
	}
	min := minimum()
	if min == "" || compareVersions(min, bootedVersion()) <= 0 {
		return coreNeed{}
	}
	return coreNeed{core: staged[0], image: min}
}

// coreFailed lists the cores that did not start.
func coreFailed() []string {
	b, _ := os.ReadFile(coreFailedFile)
	return strings.Fields(string(b))
}

// markCoreFailed writes down (failed) or forgets a core that did not start.
func markCoreFailed(v string, failed bool) {
	list := slices.DeleteFunc(coreFailed(), func(s string) bool { return s == v })
	if failed {
		list = append(list, v)
	}
	if len(list) == 0 {
		_ = os.Remove(coreFailedFile)
		return
	}
	if err := os.WriteFile(coreFailedFile, []byte(strings.Join(list, "\n")+"\n"), 0o644); err != nil {
		log.Warn("the cores that did not start were not written down", "error", err)
	}
}

// coreUpdate merges the newest staged core extension and restarts the
// daemon and Caddy on it; if they do not come back, the one before goes
// back and no boot tries the new one again by itself. A core that needs a
// newer image than the host runs is refused.
func (x *deployRun) coreUpdate(ctx context.Context) (string, string) {
	prev := activeCore()
	if need := x.coreWaits(ctx); need.core != "" {
		x.d.Version = need.core
		return DeployFailed, fmt.Sprintf("%s, and the host runs OS Image %s; install the OS Image and reboot", need, bootedVersion())
	}
	x.step(StepApply)
	if out, err := x.cmd(ctx, 10*time.Minute, nil, sysupdateBin, "--component=homelab-core", "--verify=no", "update"); err != nil {
		return DeployFailed, "sysupdate: " + strings.TrimSpace(lastLines(out, 5))
	}
	now := activeCore()
	x.d.Version = now
	if now == prev {
		x.unchanged("Already the newest Live Extension " + now)
		return DeployHealthy, ""
	}
	// A unit in its own mount namespace (Caddy) keeps the old /usr until it
	// restarts; a reload is not enough.
	x.step(StepRestart)
	x.restartsFrom = x.restarts(ctx)
	if _, err := x.cmd(ctx, 2*time.Minute, nil, "systemctl", "restart", "homelab-daemon.service", "caddy.service"); err != nil {
		x.logf("the restart reported: %v", err)
	}
	x.step(StepHealth)
	why := x.waitHealthy(ctx)
	if why == "" {
		// Asked for and healthy: an earlier failure of it is forgotten.
		markCoreFailed(now, false)
		return DeployHealthy, ""
	}
	if prev == "" {
		return DeployFailed, why
	}
	x.mu.Lock()
	x.d.RollingBack = true
	x.mu.Unlock()
	x.phase("Roll back")
	markCoreFailed(now, true)
	if err := os.Remove(coreExtLink); err == nil || errors.Is(err, os.ErrNotExist) {
		_ = os.Symlink(filepath.Join("..", filepath.Base(coreExtDir), "homelab-core_"+prev+".raw"), coreExtLink)
	}
	_, _ = x.cmd(ctx, time.Minute, nil, "systemd-sysext", "refresh")
	_, _ = x.cmd(ctx, 2*time.Minute, nil, "systemctl", "restart", "homelab-daemon.service", "caddy.service")
	if again := x.waitHealthy(ctx); again != "" {
		return DeployFailed, why + "; Live Extension " + prev + " did not come back either: " + again
	}
	return DeployRolledBack, why
}

// imageUpdate installs the newest staged image into the free slot; it boots
// at the next reboot, which this may start.
func (x *deployRun) imageUpdate(ctx context.Context) (string, string) {
	v, why := x.installImage(ctx)
	if why != "" {
		return DeployFailed, why
	}
	if v == "" {
		return DeployHealthy, ""
	}
	return x.rebootChoice(ctx)
}

// install installs what is staged in the order that keeps the host on a
// working pair: the image into the free slot (nothing runs it yet), then
// the core extension, which is checked and put back when it does not start,
// and only then the reboot into the new image. A core that needs the new
// image is left for that image's first boot, which applies it.
//
// When the host reboots into the new image now, the staged core is left
// for that boot as well: restarting the daemon on it first would only add a
// restart before the reboot. The boot applies it (core-at-boot) and goes
// back to the core before when the daemon does not answer (boot-check).
func (x *deployRun) install(ctx context.Context) (string, string) {
	image, why := x.installImage(ctx)
	if why != "" {
		return DeployFailed, why
	}
	if image != "" && x.o.Reboot == "now" {
		x.logf("Live Extension activation is deferred until OS Image %s boots", image)
		return x.rebootChoice(ctx)
	}
	if need := x.coreWaits(ctx); image != "" && need.core != "" && need.metBy(image) {
		x.logf("%s: activation is deferred until OS Image %s boots", need, image)
		return x.rebootChoice(ctx)
	}
	result, reason := x.coreUpdate(ctx)
	if image == "" {
		return result, reason
	}
	x.d.Version = image
	if result != DeployHealthy {
		return result, reason + "; OS Image " + image + " is installed and pending reboot"
	}
	return x.rebootChoice(ctx)
}

// installImage puts the newest staged image in the free slot and returns its
// version, "" when the host already has the newest; why says what failed.
func (x *deployRun) installImage(ctx context.Context) (version, why string) {
	booted := bootedVersion()
	x.step(StepInstall)
	if out, err := x.cmd(ctx, 30*time.Minute, nil, sysupdateBin, "--verify=no", "update"); err != nil {
		return "", "sysupdate: " + strings.TrimSpace(lastLines(out, 5))
	}
	vs := parseUKIs(ukiNames(), booted)
	if len(vs) == 0 || compareVersions(vs[0].Version, booted) <= 0 {
		x.unchanged("Already the newest image " + booted)
		return "", ""
	}
	x.d.Version = vs[0].Version
	// A default set by hand (bootImage) would keep the host on the version
	// it names: a new version takes over again.
	if loaderVar("LoaderEntryDefault") != "" {
		if _, err := x.cmd(ctx, time.Minute, nil, "bootctl", "set-default", ""); err != nil {
			x.logf("the default boot entry could not be cleared: %v", err)
		}
	}
	return vs[0].Version, ""
}

// rebootChoice does what the operation was asked to do after a new image is
// in its slot: leave it for the next reboot, reboot now, or at a time.
func (x *deployRun) rebootChoice(ctx context.Context) (string, string) {
	switch reboot := x.o.Reboot; reboot {
	case "":
		x.phase("Installed " + x.d.Version + "; it boots at the next reboot")
	case "now":
		x.phase("Installed " + x.d.Version + "; rebooting")
		fin := x.now()
		x.d.Result, x.d.FinishedAt = DeployHealthy, &fin
		if err := x.save(); err != nil {
			return DeployFailed, err.Error()
		}
		x.notifyTerminal(ctx)
		if _, err := x.cmd(ctx, time.Minute, nil, "systemctl", "reboot"); err != nil {
			return DeployFailed, "the reboot did not start: " + err.Error()
		}
	default:
		x.phase("Installed " + x.d.Version + "; rebooting at " + reboot)
		if _, err := x.cmd(ctx, time.Minute, nil, "shutdown", "-r", reboot); err != nil {
			return DeployFailed, "the reboot could not be scheduled: " + err.Error()
		}
	}
	return DeployHealthy, ""
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
