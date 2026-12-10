package imagecheck

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var imageVersionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// versionPlan is which versions in image/out a run installs and updates.
// When Next has a homelab_<Next>.image file naming an earlier image, Next is
// a core-only release: NextImage is that earlier image (equal to Version),
// Broken is empty, and Under is empty (there is no new installer).
type versionPlan struct {
	Versions              []string // versions used, oldest first
	Version, Next, Broken string   // installed first, updated to, installed broken
	NextImage             string   // image Next runs on (Next itself, or an earlier version it reuses)
	Latest                string   // the version under test: Next when set, else Version
	Under                 string   // what steps 14 on install from their own stick; empty when core-only
	Skipped               []string // versions in out that were not used
}

// CoreOnly reports whether the release under test reuses an earlier image.
func (p versionPlan) CoreOnly() bool {
	return p.Next != "" && p.NextImage != "" && p.NextImage != p.Next
}

// ImageOf is the image version that release v runs on: NextImage for a
// core-only Next, otherwise v itself.
func (p versionPlan) ImageOf(v string) string {
	if v == p.Next && p.NextImage != "" {
		return p.NextImage
	}
	return v
}

// versionLess orders versions as sort -V does, for the ones the image has
// (numbers between dots).
func versionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, errx := strconv.ParseUint(as[i], 10, 64)
		y, erry := strconv.ParseUint(bs[i], 10, 64)
		if errx == nil && erry == nil {
			if x != y {
				return x < y
			}
			continue
		}
		if as[i] != bs[i] {
			return as[i] < bs[i]
		}
	}
	return len(as) < len(bs)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// readImagePointer reads homelab_<v>.image when present. Absent, it returns
// (v, false, nil). Present, it validates that the file names v or an older
// version.
func readImagePointer(out, v string) (string, bool, error) {
	b, err := os.ReadFile(filepath.Join(out, "homelab_"+v+".image"))
	if os.IsNotExist(err) {
		return v, false, nil
	}
	if err != nil {
		return "", false, err
	}
	img := strings.TrimSpace(string(b))
	if !imageVersionRE.MatchString(img) {
		return "", true, fmt.Errorf("homelab_%s.image names no version: %q", v, img)
	}
	if img != v && !versionLess(img, v) {
		return "", true, fmt.Errorf("homelab_%s.image names %s, which is not older than %s", v, img, v)
	}
	return img, true, nil
}

// resolveVersions picks the versions to check from out (or from versionsEnv,
// space-separated, when set).
func resolveVersions(out, versionsEnv string) (versionPlan, error) {
	if versionsEnv != "" {
		return resolveExplicitVersions(out, strings.Fields(versionsEnv))
	}
	seen := map[string]bool{}
	var all []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			all = append(all, v)
		}
	}
	for _, pat := range []struct{ glob, suffix string }{
		{"homelab_*.efi", ".efi"},
		{"homelab_*.image", ".image"},
	} {
		files, _ := filepath.Glob(filepath.Join(out, pat.glob))
		for _, f := range files {
			add(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "homelab_"), pat.suffix))
		}
	}
	sort.Slice(all, func(i, j int) bool { return versionLess(all[i], all[j]) })
	if len(all) == 0 {
		return versionPlan{}, fmt.Errorf("no image in %s: run make image first", out)
	}

	newest := all[len(all)-1]
	img, _, err := readImagePointer(out, newest)
	if err != nil {
		return versionPlan{}, err
	}
	if img != newest {
		imgTarget, _, err := readImagePointer(out, img)
		if err != nil {
			return versionPlan{}, err
		}
		if imgTarget != img {
			return versionPlan{}, fmt.Errorf("homelab_%s.image names %s, which itself reuses %s", newest, img, imgTarget)
		}
		if !fileExists(filepath.Join(out, "homelab_"+img+".efi")) {
			return versionPlan{}, fmt.Errorf("version %s reuses image %s, which is not in %s", newest, img, out)
		}
		var skipped []string
		for _, v := range all {
			if v != img && v != newest {
				skipped = append(skipped, v)
			}
		}
		return versionPlan{
			Versions:  []string{img, newest},
			Version:   img,
			Next:      newest,
			NextImage: img,
			Latest:    newest,
			Skipped:   skipped,
		}, nil
	}

	// The newest version has its own image: consider only versions with
	// their own UKI, leaving any earlier core-only files unused.
	var own, skipped []string
	for _, v := range all {
		target, _, err := readImagePointer(out, v)
		if err != nil {
			return versionPlan{}, err
		}
		if target == v && fileExists(filepath.Join(out, "homelab_"+v+".efi")) {
			own = append(own, v)
		} else {
			skipped = append(skipped, v)
		}
	}
	if len(own) == 0 {
		return versionPlan{}, fmt.Errorf("no image %s in %s", newest, out)
	}
	if len(own) > 3 {
		skipped = append(skipped, own[:len(own)-3]...)
		own = own[len(own)-3:]
	}
	sort.Slice(skipped, func(i, j int) bool { return versionLess(skipped[i], skipped[j]) })
	return buildFullPlan(out, own, skipped), nil
}

func resolveExplicitVersions(out string, vs []string) (versionPlan, error) {
	if len(vs) == 0 {
		return versionPlan{}, fmt.Errorf("no image in %s: run make image first", out)
	}
	if len(vs) > 3 {
		return versionPlan{}, fmt.Errorf("VERSIONS names more than three versions")
	}
	imgs := make([]string, len(vs))
	for i, v := range vs {
		img, hasPtr, err := readImagePointer(out, v)
		if err != nil {
			return versionPlan{}, err
		}
		hasEFI := fileExists(filepath.Join(out, "homelab_"+v+".efi"))
		if !hasPtr && !hasEFI {
			return versionPlan{}, fmt.Errorf("no image %s in %s", v, out)
		}
		if img == v && !hasEFI {
			return versionPlan{}, fmt.Errorf("no image %s in %s", v, out)
		}
		imgs[i] = img
	}
	if imgs[0] != vs[0] {
		return versionPlan{}, fmt.Errorf("version %s reuses image %s and has no installer to start from", vs[0], imgs[0])
	}
	if len(vs) >= 2 && imgs[1] != vs[1] {
		if imgs[1] != vs[0] {
			return versionPlan{}, fmt.Errorf("version %s reuses image %s, not %s", vs[1], imgs[1], vs[0])
		}
		if len(vs) == 3 {
			return versionPlan{}, fmt.Errorf("version %s reuses image %s and takes no third version", vs[1], imgs[1])
		}
		return versionPlan{
			Versions:  vs,
			Version:   vs[0],
			Next:      vs[1],
			NextImage: imgs[1],
			Latest:    vs[1],
		}, nil
	}
	if len(vs) == 3 && imgs[2] != vs[2] {
		return versionPlan{}, fmt.Errorf("third version %s reuses image %s; a broken variant needs its own image", vs[2], imgs[2])
	}
	return buildFullPlan(out, vs, nil), nil
}

func buildFullPlan(out string, vs, skipped []string) versionPlan {
	p := versionPlan{
		Versions: vs,
		Version:  vs[0],
		Latest:   vs[0],
		Under:    vs[0],
		Skipped:  skipped,
	}
	if len(vs) >= 2 {
		p.Next = vs[1]
		p.NextImage = vs[1]
		p.Latest = vs[1]
		if fileExists(filepath.Join(out, "homelab_"+p.Next+".raw")) {
			p.Under = p.Next
		}
	}
	if len(vs) >= 3 {
		p.Broken = vs[2]
	}
	return p
}

// checkFiles verifies that every file the planned run needs is in out.
func checkFiles(out string, p versionPlan) error {
	needs := func(v string, pats ...string) error {
		for _, pat := range pats {
			m, _ := filepath.Glob(filepath.Join(out, pat))
			if len(m) == 0 {
				return fmt.Errorf("image %s is incomplete in %s: no %s (run make image again)", v, out, pat)
			}
		}
		return nil
	}
	if err := needs(p.Version, "homelab_"+p.Version+".raw", "core/homelab-core_"+p.Version+".raw"); err != nil {
		return err
	}
	if p.CoreOnly() {
		// Step 9 publishes the reused image release on the fixture server
		// before publishing the core-only release that points at it.
		if err := needs(p.Version, "homelab_"+p.Version+".efi", "homelab_"+p.Version+".root*.raw"); err != nil {
			return err
		}
		if err := needs(p.Next, "homelab_"+p.Next+".image", "core/homelab-core_"+p.Next+".raw"); err != nil {
			return err
		}
	} else if p.Next != "" {
		if err := needs(p.Next, "homelab_"+p.Next+".efi", "homelab_"+p.Next+".root*.raw", "core/homelab-core_"+p.Next+".raw"); err != nil {
			return err
		}
	}
	if p.Broken != "" {
		if err := needs(p.Broken, "homelab_"+p.Broken+".efi", "homelab_"+p.Broken+".root*.raw", "core/homelab-core_"+p.Broken+".raw"); err != nil {
			return err
		}
	}
	if p.Under != "" && p.Under != p.Version {
		if err := needs(p.Under, "homelab_"+p.Under+".raw"); err != nil {
			return err
		}
	}
	return nil
}
