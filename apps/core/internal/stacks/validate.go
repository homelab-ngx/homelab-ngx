package stacks

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ManifestHost is what manifest validation knows of the host a manifest is
// for. The zero value is no host: the rules alone, as `homelab stacks fmt`
// runs them.
type ManifestHost struct {
	// Domain resolves route labels; "" leaves them labels.
	Domain string
	// NeedDomain refuses a route label left without a domain: the host has
	// no domain to serve it under.
	NeedDomain bool
	// StateDir is the stacks state directory path variables must stay out
	// of; "" skips that rule.
	StateDir string
	// StorePath is the repo's tree, for the icon files the manifest names;
	// "" skips them.
	StorePath string
	// Dir is the folder of the repo the stack is in; the manifest's icon
	// files are relative to it. "" is the repo's root.
	Dir string
	// Name is the name the stack is installed under, for its host units;
	// "" uses the manifest's own.
	Name string
}

// ValidatedManifest is a manifest that passed manifest validation.
type ValidatedManifest struct {
	Manifest Manifest
	// MinVersion is the lowest 1.x version that defines every field and rule
	// the manifest uses. The host stores it with the manifest.
	MinVersion string
	// Unknown are the fields this host does not know, by dotted path. They
	// are ignored; each caller shows them its own way.
	Unknown []string
}

// ManifestTooNewError is a manifest that declares a newer 1.x version than
// this host reads and fails this host's rules.
type ManifestTooNewError struct {
	Declared string // the manifest's version
	Readable string // the newest version this host reads
	Err      error  // the rule it fails here
}

func (e *ManifestTooNewError) Error() string {
	return fmt.Sprintf("the manifest is version %s and this host reads %s: %v", e.Declared, e.Readable, e.Err)
}

func (e *ManifestTooNewError) Unwrap() error { return e.Err }

// ValidateManifest is manifest validation: the one check a manifest gets
// when it comes in, from a fetch, a draft, `homelab stacks fmt` or
// `homelab stacks build`. It decodes data, runs the rules and the host
// checks, and returns the manifest with its minimum version and the fields
// it ignores; the fields come back with an error too. A stored manifest is
// not validated again (storedread.go).
func ValidateManifest(data []byte, h ManifestHost) (ValidatedManifest, error) {
	// The fields it ignores are found first: a typo is shown with the rule
	// it breaks.
	found := ValidatedManifest{Unknown: unknownManifestFields(data)}
	ver, err := peekV1Version(data)
	if err != nil {
		return found, err
	}
	v, m, err := decodeV1Manifest(data, normalizeDomain(h.Domain))
	if err == nil {
		err = v.validate(m, h.StateDir)
	}
	if err != nil {
		if ver.minor > HostManifestMinor() {
			return found, &ManifestTooNewError{Declared: ver.raw, Readable: HostManifestVersion(), Err: err}
		}
		return found, err
	}
	if err := hostChecks(m, h); err != nil {
		return found, err
	}
	found.Manifest, found.MinVersion = m, minorVersion(manifestMinMinor(m))
	return found, nil
}

// hostChecks are the checks that need the host: the install name's units,
// the icon files in the repo, and a domain for the routes.
func hostChecks(m Manifest, h ManifestHost) error {
	if h.Name != "" {
		if err := hostUnitsClash(h.Name, m); err != nil {
			return err
		}
	}
	if h.StorePath != "" {
		if err := CheckIconFiles(h.StorePath, h.Dir, m); err != nil {
			return err
		}
	}
	if h.NeedDomain {
		for i, r := range grantsOf[Route](m.GrantEntries()) {
			if IsLabel(r.Host) {
				return fmt.Errorf("routes[%d].host %q is a label, and this host has no domain to serve it under (services.homelab-daemon.stacks.domain)", i, r.Host)
			}
		}
	}
	return nil
}

// RouteHostWarnings reports route grants whose host is a full hostname instead
// of a single label. Full hostnames stay accepted (and keep their grant key),
// and the host uses their first label when seeding a route.
func RouteHostWarnings(data []byte) []string {
	var raw struct {
		Grants struct {
			Routes []Route `json:"routes"`
		} `json:"grants"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil
	}
	var out []string
	for i, r := range raw.Grants.Routes {
		if r.Host == "" || IsLabel(r.Host) {
			continue
		}
		label, _, _ := strings.Cut(r.Host, ".")
		out = append(out, fmt.Sprintf("grants.routes[%d].host %q is a full hostname; use the label %q instead (the host assigns the domain)", i, r.Host, label))
	}
	return out
}

// peekV1Version reads data's version and refuses one that is not 1.x.
func peekV1Version(data []byte) (manifestVersion, error) {
	ver, err := peekManifestVersion(data)
	if err != nil {
		return ver, err
	}
	if !ver.isStr {
		return ver, fmt.Errorf("version: %d is not supported (this daemon reads version %d.x; use \"homelab stacks migrate\" from v0.6.13 to move an older manifest to \"1.0\")", ver.legacy, ManifestMajor)
	}
	if ver.major < ManifestMajor {
		return ver, fmt.Errorf("version: %q is not supported (this daemon reads version %d.x; use \"homelab stacks migrate\" from v0.6.13 to move an older manifest to \"1.0\")", ver.raw, ManifestMajor)
	}
	if ver.major != ManifestMajor {
		return ver, fmt.Errorf("version: %q is not supported (this daemon reads version %d.x)", ver.raw, ManifestMajor)
	}
	return ver, nil
}
