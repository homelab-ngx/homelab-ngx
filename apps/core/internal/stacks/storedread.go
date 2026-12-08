package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// Codes of an invalid stack: one whose stored manifest this host cannot read.
const (
	// CodeManifestTooNew: the manifest needs a newer 1.x minor than this host
	// reads, and fails this host's rules.
	CodeManifestTooNew StackInvalidCode = "manifest_too_new"
	// CodeManifestUnreadable: the stored manifest cannot be decoded.
	CodeManifestUnreadable StackInvalidCode = "manifest_unreadable"
)

var (
	hostMinorOnce sync.Once
	hostMinor     int
)

// HostManifestMinor is the newest 1.x minor this host reads: the embedded
// schema's x-minor. Nothing else states it.
func HostManifestMinor() int {
	hostMinorOnce.Do(func() {
		var head struct {
			Minor string `json:"x-minor"`
		}
		if err := json.Unmarshal(ManifestSchema, &head); err != nil {
			panic(fmt.Sprintf("stacks: the embedded manifest schema: %v", err))
		}
		maj, min, ok := parseMajorMinor(head.Minor)
		if !ok || maj != ManifestMajor {
			panic(fmt.Sprintf("stacks: the embedded manifest schema's x-minor %q is not %d.x", head.Minor, ManifestMajor))
		}
		hostMinor = min
	})
	return hostMinor
}

// HostManifestVersion is HostManifestMinor as a "major.minor" version.
func HostManifestVersion() string { return minorVersion(HostManifestMinor()) }

func minorVersion(minor int) string { return fmt.Sprintf("%d.%d", ManifestMajor, minor) }

// storedMinor reads a stored minimum version. An empty one, stored before
// the host kept it, counts as 1.0; so does one it cannot read, which then
// gets the full rules only if its declared version asks for them.
func storedMinor(v string) int {
	if maj, min, ok := parseMajorMinor(v); ok && maj == ManifestMajor {
		return min
	}
	return 0
}

// manifestMinMinor is the lowest 1.x minor that defines every field m uses
// (each field's x-since in the schema) and every rule it relies on (the grant
// kinds' MinMinor). Manifest validation computes it; the host stores it with
// the manifest.
func manifestMinMinor(m Manifest) (int, error) {
	v, err := v1FromManifest(m, "")
	if err != nil {
		return 0, err
	}
	return minorOfNode(v1ManifestNode(v, m.GrantEntries()), m), nil
}

func minorOfNode(root jsonNode, m Manifest) int {
	minor := minManifestMinor(root, embeddedManifestSchema())
	for _, spec := range grantKindsInOrder() {
		if spec.MinMinor == nil {
			continue
		}
		if gm := spec.MinMinor(entriesOfKind(m.GrantEntries(), spec.Kind)); gm > minor {
			minor = gm
		}
	}
	return minor
}

// tooNew is the answer to a manifest that declares a newer 1.x minor than
// this host reads and fails this host's rules.
func tooNew(status int, declared string, cause error) *httpx.Problem {
	p := &httpx.Problem{Status: status, Code: string(CodeManifestTooNew), Title: http.StatusText(status),
		Detail: fmt.Sprintf("the manifest needs version %s and this host reads %s: %v", declared, HostManifestVersion(), cause)}
	return p.With("declared_version", declared).With("readable_version", HostManifestVersion())
}

// readStored reads a manifest this host stored: one it accepted through
// manifest validation, with the minimum version it computed then. Up to the
// host's version it is read as accepted, without the rules: a rule tightened
// since applies to the next manifest, not to this one. A newer minimum
// version (after the host went back to an older release) gets this host's
// rules in full. The error is an invalid stack's problem: manifest_too_new
// or manifest_unreadable. With manifest_too_new the decoded manifest comes
// back too, for what only reads its folders (folderManifest); nothing else
// may use it.
func readStored(raw, minVersion, domain, stateDir string) (Manifest, error) {
	data := []byte(raw)
	v, err := peekV1Version(data)
	if err != nil {
		return Manifest{}, unreadable(err)
	}
	dv, m, err := decodeV1Manifest(data, normalizeDomain(domain))
	if err != nil {
		// A newer manifest may use a value this host does not decode.
		if newer := max(storedMinor(minVersion), v.minor); newer > HostManifestMinor() {
			return Manifest{}, tooNew(http.StatusConflict, minorVersion(newer), err)
		}
		return Manifest{}, unreadable(err)
	}
	if storedMinor(minVersion) <= HostManifestMinor() {
		return m, nil
	}
	if err := dv.validate(m, stateDir); err != nil {
		declared := minVersion
		if v.minor > storedMinor(minVersion) {
			declared = v.raw
		}
		return m, tooNew(http.StatusConflict, declared, err)
	}
	return m, nil
}

func unreadable(err error) *httpx.Problem {
	return httpx.Conflict(string(CodeManifestUnreadable), "the stored manifest cannot be read: %v", err).
		With("readable_version", HostManifestVersion())
}

// invalidCode is the code of an error that makes a stack invalid: its stored
// manifest is one this host cannot read.
func invalidCode(err error) (StackInvalidCode, bool) {
	var p *httpx.Problem
	if errors.As(err, &p) {
		if c := StackInvalidCode(p.Code); c == CodeManifestTooNew || c == CodeManifestUnreadable {
			return c, true
		}
	}
	return "", false
}

// invalidView is the Stack view's account of such an error.
func invalidView(err error) *StackInvalid {
	var p *httpx.Problem
	code, ok := invalidCode(err)
	if !ok || !errors.As(err, &p) {
		return nil
	}
	v := &StackInvalid{Code: code, ReadableVersion: HostManifestVersion()}
	if d, ok := p.Ext["declared_version"].(string); ok {
		v.DeclaredVersion = d
	}
	return v
}

// invalid is the error that makes the stack invalid, or nil: its fetched,
// approved or running manifest is one this host cannot read. Start, update
// and approve answer it; boot does not start the stack.
func (s *Service) invalid(ctx context.Context, r store.Stack) error {
	reads := []func() error{
		func() error { _, err := s.fetchedManifest(r); return err },
		func() error { _, _, err := s.approvedManifest(r); return err },
		func() error { _, err := s.runningManifest(ctx, r); return err },
	}
	for _, read := range reads {
		if err := read(); err != nil {
			if _, ok := invalidCode(err); ok {
				return err
			}
		}
	}
	return nil
}

func (s *Service) readStored(raw, minVersion string) (Manifest, error) {
	return readStored(raw, minVersion, s.hostDomain(), s.host.StateDir)
}

// fetchedManifest reads the stack's fetched manifest as stored.
func (s *Service) fetchedManifest(r store.Stack) (Manifest, error) {
	return s.readStored(r.FetchedManifest, r.FetchedMinVersion)
}

// approvedManifest reads the stack's approved manifest as stored; false when
// nothing is approved.
func (s *Service) approvedManifest(r store.Stack) (Manifest, bool, error) {
	if r.ApprovedRev == "" {
		return Manifest{}, false, nil
	}
	m, err := s.readStored(r.ApprovedManifest, r.ApprovedMinVersion)
	return m, true, err
}

// approvedRead is approvedManifest for a caller that knows something is
// approved.
func (s *Service) approvedRead(r store.Stack) (Manifest, error) {
	return s.readStored(r.ApprovedManifest, r.ApprovedMinVersion)
}

// genManifest reads the manifest a generation was built from, as stored.
func (s *Service) genManifest(g *store.StackGeneration) (Manifest, error) {
	return s.readStored(g.Manifest, g.MinVersion)
}
