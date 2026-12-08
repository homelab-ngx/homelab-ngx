package marketplace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/source"
)

const (
	// IndexFile is the marketplace index at a marketplace repo's root: the
	// hand-kept list of the stacks the marketplace lists.
	IndexFile = "marketplace.json"

	// IndexVersion is the marketplace index format version this daemon knows.
	IndexVersion = "2.0"

	// IndexMajor is the major version of the marketplace index format.
	IndexMajor = 2

	// IndexSchemaURL is the public JSON Schema URL for version 2.x indexes.
	IndexSchemaURL = "https://homelab-ngx.com/schema/marketplace-2.json"

	// MaxIndexSize bounds the raw index file in bytes (1 MiB).
	MaxIndexSize = 1 << 20

	// MaxStacks bounds the number of stack entries in one index.
	MaxStacks = 1000
)

// Index is a parsed marketplace index.
type Index struct {
	Version string       `json:"version"`
	Stacks  []IndexEntry `json:"stacks"`
}

// IndexEntry is one stack listed in a marketplace index: its source and
// whether the marketplace features it. What the stack is comes from its own
// manifest, which the host reads. An entry the index gives as a path (a
// folder of the marketplace's own repo) holds the marketplace's source, its
// branch included, with that folder.
type IndexEntry struct {
	Source   string `json:"source"`
	Featured bool   `json:"featured,omitempty"`
}

// sharedSpace is 100.64.0.0/10, carrier-grade NAT and tailnet addresses.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

var majorMinorRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// ParseIndex validates and decodes the marketplace index of market, the
// marketplace's own source: a path entry is a folder of market's repo, on
// market's branch.
//
// Validation has two levels:
//   - Structural faults (over MaxIndexSize, invalid JSON, missing or non-2.x
//     version, stacks missing or not an array, over MaxStacks entries) refuse
//     the whole index with an error.
//   - Per-entry faults (not an object, neither or both of source and path, a
//     source that is not a public git repo, a path that is not a folder of
//     the repo, featured not a boolean, a stack listed twice) drop only that
//     entry and increment skipped. Two folders of one repo are two stacks.
//
// Unknown fields at any level are ignored so a newer 2.x index does not
// break an older host.
func ParseIndex(data []byte, market source.Source) (idx Index, skipped int, err error) {
	if len(data) > MaxIndexSize {
		return Index{}, 0, fmt.Errorf("index is larger than %d bytes", MaxIndexSize)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Index{}, 0, errors.New("decode: index must be a JSON object")
	}

	var raw struct {
		Version json.RawMessage `json:"version"`
		Stacks  json.RawMessage `json:"stacks"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&raw); err != nil {
		return Index{}, 0, fmt.Errorf("decode: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Index{}, 0, errors.New("decode: trailing data after the index")
	}

	ver, err := parseIndexVersion(raw.Version)
	if err != nil {
		return Index{}, 0, err
	}

	rawStacksTrimmed := bytes.TrimSpace(raw.Stacks)
	if len(rawStacksTrimmed) == 0 || rawStacksTrimmed[0] != '[' {
		return Index{}, 0, errors.New("stacks: must be an array")
	}
	var rawStacks []json.RawMessage
	if err := json.Unmarshal(rawStacksTrimmed, &rawStacks); err != nil {
		return Index{}, 0, fmt.Errorf("stacks: %w", err)
	}
	if len(rawStacks) > MaxStacks {
		return Index{}, 0, fmt.Errorf("stacks: more than %d entries", MaxStacks)
	}

	valid := make([]IndexEntry, 0, len(rawStacks))
	seen := map[string]bool{}
	for _, elem := range rawStacks {
		e, ok := parseEntry(elem, market)
		if !ok {
			skipped++
			continue
		}
		src, _ := source.ParseStored(e.Source)
		if seen[src.Key()] {
			skipped++
			continue
		}
		seen[src.Key()] = true
		valid = append(valid, e)
	}

	return Index{Version: ver, Stacks: valid}, skipped, nil
}

// parseEntry reads one entry of the stacks array: a source, or a path in
// market's repo.
func parseEntry(elem json.RawMessage, market source.Source) (IndexEntry, bool) {
	entry := bytes.TrimSpace(elem)
	if len(entry) == 0 || entry[0] != '{' {
		return IndexEntry{}, false
	}
	var e struct {
		Source   *string `json:"source"`
		Path     *string `json:"path"`
		Featured *bool   `json:"featured"`
	}
	if err := json.Unmarshal(entry, &e); err != nil {
		return IndexEntry{}, false
	}
	var src source.Source
	var err error
	switch {
	case e.Source != nil && e.Path == nil:
		src, err = source.ParseStored(*e.Source)
	case e.Path != nil && e.Source == nil && *e.Path != "" && !market.IsZero() && market.Dir() == "":
		src, err = market.In(*e.Path)
	default:
		return IndexEntry{}, false
	}
	if err != nil || !public(src) {
		return IndexEntry{}, false
	}
	out := IndexEntry{Source: src.String()}
	if e.Featured != nil {
		out.Featured = *e.Featured
	}
	return out, true
}

// public reports whether src is read the way a marketplace reads repos:
// over https, with no key or token.
func public(src source.Source) bool {
	switch src.Forge() {
	case source.GitHub:
		return true
	case source.Git:
		if src.IsSSH() {
			return false
		}
		// A host given as an address must be a public one, so that a
		// marketplace cannot point the host's git at its own network.
		u, _, _ := src.Remote()
		if pu, err := url.Parse(u); err == nil {
			if a, err := netip.ParseAddr(strings.Trim(pu.Hostname(), "[]")); err == nil {
				return a.IsGlobalUnicast() && !a.IsPrivate() && !sharedSpace.Contains(a.Unmap())
			}
		}
		return true
	}
	return false
}

func parseIndexVersion(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", fmt.Errorf("version: is required (use %q)", IndexVersion)
	}
	if trimmed[0] != '"' {
		return "", fmt.Errorf("version: must be a string (such as %q)", IndexVersion)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("version: %w", err)
	}
	parts := majorMinorRE.FindStringSubmatch(s)
	if parts == nil {
		return "", fmt.Errorf("version: %q must be \"major.minor\" (such as %q)", s, IndexVersion)
	}
	if maj, err := strconv.Atoi(parts[1]); err != nil || maj != IndexMajor {
		return "", fmt.Errorf("version: %q is not supported (this daemon reads version %d.x)", s, IndexMajor)
	}
	return s, nil
}
