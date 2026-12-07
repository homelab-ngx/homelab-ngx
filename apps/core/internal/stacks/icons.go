package stacks

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The forms of a version 9 icon, as IconKind tells them apart.
const (
	// IconURL is an https URL.
	IconURL = "url"
	// IconFile is a file in the stack's repo, relative to its root.
	IconFile = "file"
	// IconSlug is a name in the dashboard-icons set, such as jellyfin.
	IconSlug = "slug"
)

// IconKind is the form of icon s: a URL when it starts with https://, a
// file in the repo when it holds a '/' or a '.', and a slug otherwise. It
// does not check s; Validate does.
func IconKind(s string) string {
	switch {
	case strings.HasPrefix(s, "https://"):
		return IconURL
	case strings.ContainsAny(s, "/."):
		return IconFile
	default:
		return IconSlug
	}
}

// maxIconURL bounds an icon URL.
const maxIconURL = 500

// MaxIconFile bounds an icon file in a stack's repo.
const MaxIconFile = 256 << 10

// iconExts are the image types an icon file may be.
var iconExts = []string{".svg", ".png", ".webp"}

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// validIcon checks one icon in any of its forms.
func validIcon(s string) error {
	switch IconKind(s) {
	case IconURL:
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || len(s) > maxIconURL || strings.ContainsAny(s, " \t\r\n") {
			return fmt.Errorf("%q is not an https URL of at most %d bytes", s, maxIconURL)
		}
	case IconFile:
		if strings.Contains(s, "://") {
			return fmt.Errorf("%q: a URL must start with https://", s)
		}
		if strings.HasPrefix(s, "/") || path.Clean(s) != s || s == ".." || strings.HasPrefix(s, "../") ||
			strings.ContainsAny(s, "\\:\n\x00") {
			return fmt.Errorf("%q must be a plain path in the repo, such as icons/app.svg", s)
		}
		if !slices.Contains(iconExts, strings.ToLower(path.Ext(s))) {
			return fmt.Errorf("%q must be an .svg, .png or .webp file", s)
		}
	default:
		if !slugRE.MatchString(s) {
			return fmt.Errorf("%q is not an https URL, a file in the repo or an icon name of a-z, 0-9 and '-'", s)
		}
	}
	return nil
}

// maxServiceLabel bounds a service's display label.
const maxServiceLabel = 40

// validateIcons checks apps_pinned, icon and per-service fields of services[].
func (m Manifest) validateIcons() error {
	if m.AppsPinned {
		if m.Version < 13 {
			return errors.New("version: apps_pinned needs version 13")
		}
		if len(m.appPackages()) > 0 {
			return errors.New("apps_pinned: the stack names a service's package, which comes from nixpkgs; give one or the other")
		}
	}
	if m.Version < 9 {
		if m.Icon != "" || len(m.Services) > 0 {
			return errors.New("version: icon and services need version 9")
		}
		return nil
	}
	if m.Icon != "" {
		if err := validIcon(m.Icon); err != nil {
			return fmt.Errorf("icon: %w", err)
		}
	}
	for i, s := range m.Services {
		f := fmt.Sprintf("services[%d]", i)
		if !unitRE.MatchString(s.Unit) {
			return fmt.Errorf("%s.unit: %q is not a .service unit name", f, s.Unit)
		}
		if slices.ContainsFunc(m.Services[:i], func(o ServiceMeta) bool { return o.Unit == s.Unit }) {
			return fmt.Errorf("%s.unit: %q is listed twice", f, s.Unit)
		}
		if s.Icon == "" {
			if m.Version < 14 {
				return fmt.Errorf("%s.icon: a service needs an icon", f)
			}
		} else if err := validIcon(s.Icon); err != nil {
			return fmt.Errorf("%s.icon: %w", f, err)
		}
		if s.Package != "" {
			if m.Version < 13 {
				return fmt.Errorf("version: %s.package needs version 13", f)
			}
			if !packageRE.MatchString(s.Package) {
				return fmt.Errorf("%s.package: %q is not a nixpkgs attribute, such as mealie or python3Packages.example", f, s.Package)
			}
		}
		if s.Label != "" {
			if m.Version < 14 {
				return fmt.Errorf("version: %s.label needs version 14", f)
			}
			if strings.TrimSpace(s.Label) == "" {
				return fmt.Errorf("%s.label: label cannot be blank", f)
			}
			if len(s.Label) > maxServiceLabel || !plainText(s.Label) {
				return fmt.Errorf("%s.label: must be one line of at most %d bytes without control characters", f, maxServiceLabel)
			}
		}
		if len(s.Units) > 0 {
			if m.Version < 14 {
				return fmt.Errorf("version: %s.units needs version 14", f)
			}
			for j, u := range s.Units {
				if !serviceUnitRE.MatchString(u) {
					return fmt.Errorf("%s.units[%d]: %q is not a .service, .timer, .path or .socket unit name", f, j, u)
				}
				if u == s.Unit {
					return fmt.Errorf("%s.units[%d]: %q is the service's own unit", f, j, u)
				}
				if slices.Contains(s.Units[:j], u) {
					return fmt.Errorf("%s.units[%d]: %q is listed twice", f, j, u)
				}
			}
		}
		if len(s.Needs) > 0 {
			if m.Version < 14 {
				return fmt.Errorf("version: %s.needs needs version 14", f)
			}
			for j, n := range s.Needs {
				if !unitRE.MatchString(n) {
					return fmt.Errorf("%s.needs[%d]: %q is not a .service unit name", f, j, n)
				}
				if n == s.Unit {
					return fmt.Errorf("%s.needs[%d]: a service cannot need itself", f, j)
				}
				if slices.Contains(s.Needs[:j], n) {
					return fmt.Errorf("%s.needs[%d]: %q is listed twice", f, j, n)
				}
			}
		}
		if s.Required && m.Version < 14 {
			return fmt.Errorf("version: %s.required needs version 14", f)
		}
	}
	return nil
}

// validateServiceGraph checks the version 14 relationships across services[]
// and health.units: every declared service's main unit is in health.units,
// no unit belongs to two services, needs name services of the manifest, a
// required service only needs required services, and needs have no cycles.
func (m Manifest) validateServiceGraph() error {
	if m.Version < 14 || len(m.Services) == 0 {
		return nil
	}
	healthSet := make(map[string]bool, len(m.Health.Units))
	for _, u := range m.Health.Units {
		healthSet[u] = true
	}
	owner := make(map[string]string, len(m.Services))
	for i, s := range m.Services {
		if !healthSet[s.Unit] {
			return fmt.Errorf("services[%d].unit: %q is not in health.units", i, s.Unit)
		}
		owner[s.Unit] = s.Unit
	}
	for i, s := range m.Services {
		for j, u := range s.Units {
			if prev, ok := owner[u]; ok {
				return fmt.Errorf("services[%d].units[%d]: %q already belongs to service %q", i, j, u, prev)
			}
			owner[u] = s.Unit
		}
	}
	serviceSet := make(map[string]bool, len(m.Health.Units))
	requiredSet := map[string]bool{}
	needsOf := make(map[string][]string, len(m.Services))
	for _, s := range m.Services {
		serviceSet[s.Unit] = true
		if s.Required {
			requiredSet[s.Unit] = true
		}
		if len(s.Needs) > 0 {
			needsOf[s.Unit] = s.Needs
		}
	}
	for _, u := range m.Health.Units {
		if _, claimed := owner[u]; !claimed {
			serviceSet[u] = true
		}
	}
	for i, s := range m.Services {
		for j, n := range s.Needs {
			if !serviceSet[n] {
				if own, ok := owner[n]; ok {
					return fmt.Errorf("services[%d].needs[%d]: %q belongs to service %q; name %q instead", i, j, n, own, own)
				}
				return fmt.Errorf("services[%d].needs[%d]: %q is not a service of this manifest", i, j, n)
			}
			if s.Required && !requiredSet[n] {
				return fmt.Errorf("services[%d].needs[%d]: required service %q needs %q, which must also be required", i, j, s.Unit, n)
			}
		}
	}
	// Cycle check on needs (0 = unvisited, 1 = visiting, 2 = done).
	state := make(map[string]int, len(m.Services))
	var path []string
	var visit func(u string) error
	visit = func(u string) error {
		state[u] = 1
		path = append(path, u)
		for _, n := range needsOf[u] {
			if state[n] == 1 {
				start := slices.Index(path, n)
				cycle := append(slices.Clone(path[start:]), n)
				return fmt.Errorf("services: needs cycle: %s", strings.Join(cycle, " -> "))
			}
			if state[n] == 0 {
				if err := visit(n); err != nil {
					return err
				}
			}
		}
		path = path[:len(path)-1]
		state[u] = 2
		return nil
	}
	for _, s := range m.Services {
		if state[s.Unit] == 0 {
			if err := visit(s.Unit); err != nil {
				return err
			}
		}
	}
	return nil
}

// iconFiles are the icons of m that are files in the repo, each with the
// field that names it.
func (m Manifest) iconFiles() (fields, files []string) {
	if m.Icon != "" && IconKind(m.Icon) == IconFile {
		fields, files = append(fields, "icon"), append(files, m.Icon)
	}
	for i, s := range m.Services {
		if s.Icon != "" && IconKind(s.Icon) == IconFile {
			fields, files = append(fields, fmt.Sprintf("services[%d].icon", i)), append(files, s.Icon)
		}
	}
	return fields, files
}

// CheckIconFiles checks that every icon m names as a file is a regular file
// of at most MaxIconFile bytes in the repo tree at root. A symbolic link on
// the way is refused, so an icon cannot point outside the tree.
func CheckIconFiles(root string, m Manifest) error {
	fields, files := m.iconFiles()
	for i, file := range files {
		fi, err := lstatNoLinks(root, file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("%s: %s is not in the repo", fields[i], file)
		case err != nil:
			return fmt.Errorf("%s: %w", fields[i], err)
		case !fi.Mode().IsRegular():
			return fmt.Errorf("%s: %s is not a plain file", fields[i], file)
		case fi.Size() > MaxIconFile:
			return fmt.Errorf("%s: %s is larger than %d KiB", fields[i], file, MaxIconFile>>10)
		}
	}
	return nil
}

// lstatNoLinks stats rel under root, refusing a symbolic link at any step.
// The last step's link is returned for the caller to refuse.
func lstatNoLinks(root, rel string) (fs.FileInfo, error) {
	parts := strings.Split(rel, "/")
	p := root
	for i, part := range parts {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if err != nil || i == len(parts)-1 {
			return fi, err
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("%s is not a plain file", rel)
		}
	}
	return nil, fs.ErrNotExist // rel is never empty
}
