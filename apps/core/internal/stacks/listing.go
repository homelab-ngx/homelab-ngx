package stacks

import "strings"

// Listing is a stack as a marketplace lists it, made from its manifest by
// this host's rules.
type Listing struct {
	Name        string      `json:"name"`                  // manifest name, the suggested stack name
	Description string      `json:"description,omitempty"` // manifest description
	Icon        string      `json:"icon,omitempty"`        // a dashboard-icons slug or an https URL; "" none
	Version     string      `json:"version"`               // the version the manifest declares
	Apps        []ListedApp `json:"apps"`                  // never nil
}

// ListedApp is one of a listed stack's apps (Apps).
type ListedApp struct {
	Unit        string `json:"unit"`
	Label       string `json:"label"` // never empty: the unit without ".service" when the manifest gives none
	Description string `json:"description"`
	Upstream    string `json:"upstream,omitempty"`
	Icon        string `json:"icon,omitempty"` // a slug or an https URL; "" none
}

// ListManifest runs manifest validation on data with no host and no repo,
// so icon files are not checked, and lists the stack. A manifest that needs
// a newer host fails with *ManifestTooNewError.
func ListManifest(data []byte) (Listing, error) {
	vm, err := ValidateManifest(data, ManifestHost{})
	if err != nil {
		return Listing{}, err
	}
	m := vm.Manifest
	fallback := ""
	for _, s := range m.ResolvedServices() {
		if s.Icon != "" && IconKind(s.Icon) == IconSlug {
			fallback = s.Icon
			break
		}
	}
	l := Listing{
		Name:        m.Name,
		Description: m.Description,
		Icon:        listedIcon(m.Icon, fallback),
		Version:     m.Version,
		Apps:        []ListedApp{},
	}
	for _, a := range Apps(m) {
		label := a.Label
		if label == "" {
			label = strings.TrimSuffix(a.Unit, ".service")
		}
		l.Apps = append(l.Apps, ListedApp{
			Unit:        a.Unit,
			Label:       label,
			Description: a.Description,
			Upstream:    a.Upstream,
			Icon:        listedIcon(a.Icon, fallback),
		})
	}
	return l, nil
}

// listedIcon is icon as a listing shows it: a file in the repo, which a
// listing cannot serve, becomes fallback.
func listedIcon(icon, fallback string) string {
	if icon != "" && IconKind(icon) == IconFile {
		return fallback
	}
	return icon
}

// ValidIconSlug reports whether s is a dashboard-icons slug (slugRE).
func ValidIconSlug(s string) bool { return slugRE.MatchString(s) }
