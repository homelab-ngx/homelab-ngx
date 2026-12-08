package marketplace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
)

const (
	// IndexFile is the generated index path at a marketplace repo's root.
	IndexFile = "homelab-marketplace.json"

	// IndexVersion is the marketplace index format version this daemon knows.
	IndexVersion = "1.0"

	// IndexMajor is the major version of the marketplace index format.
	IndexMajor = 1

	// IndexSchemaURL is the public JSON Schema URL for version 1.x indexes.
	IndexSchemaURL = "https://homelab-ngx.com/schema/marketplace-1.json"

	// MaxIndexSize bounds the raw index file in bytes (2 MiB).
	MaxIndexSize = 2 << 20

	// MaxStacks bounds the number of stack entries in one index.
	MaxStacks = 1000

	// MaxServices bounds the number of services listed on one stack entry.
	MaxServices = 64

	// MaxDescription bounds a stack or service description in bytes.
	MaxDescription = 200

	// MaxServiceLabel bounds a service label in bytes.
	MaxServiceLabel = 40

	// MaxUpstream bounds a service upstream URL in bytes.
	MaxUpstream = 200

	// MaxUnit bounds a systemd unit name in bytes.
	MaxUnit = 255
)

// Index is a parsed marketplace index.
type Index struct {
	Version string       `json:"version"`
	Stacks  []IndexStack `json:"stacks"`
}

// IndexStack is one stack listed in a marketplace index.
type IndexStack struct {
	Source      string         `json:"source"`
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Description string         `json:"description,omitempty"`
	Icon        string         `json:"icon,omitempty"`
	Services    []IndexService `json:"services,omitempty"`
}

// IndexService is one service listed on a stack in a marketplace index.
type IndexService struct {
	Unit        string `json:"unit"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
	Upstream    string `json:"upstream,omitempty"`
	Icon        string `json:"icon,omitempty"`
}

var (
	majorMinorRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	slugRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	unitRE       = regexp.MustCompile(`^[A-Za-z0-9:_.@-]+\.service$`)
)

// ValidSlug reports whether s is a valid dashboard-icons slug.
func ValidSlug(s string) bool { return slugRE.MatchString(s) }

// ParseMajorMinor splits a "major.minor" version string such as "1.0".
func ParseMajorMinor(s string) (major, minor int, ok bool) {
	parts := majorMinorRE.FindStringSubmatch(s)
	if parts == nil {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[1])
	min, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

// ParseIndex validates and decodes a marketplace index.
//
// Validation has two levels:
//   - Structural faults (over MaxIndexSize, invalid JSON, missing or non-1.x
//     version, stacks missing or not an array, over MaxStacks entries) refuse
//     the whole index with an error.
//   - Per-entry faults (invalid or git+file:// source, invalid name or
//     manifest version, over MaxServices services, string over the manifest's
//     length, control character, upstream not https or with user info, icon
//     that is not a slug, malformed entry) drop only that entry and increment
//     skipped.
//
// Unknown fields at any level are ignored so a newer 1.x generator does not
// break an older host.
func ParseIndex(data []byte) (idx Index, skipped int, err error) {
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

	valid := make([]IndexStack, 0, len(rawStacks))
	for _, elem := range rawStacks {
		entry := bytes.TrimSpace(elem)
		if len(entry) == 0 || entry[0] != '{' {
			skipped++
			continue
		}
		var st IndexStack
		if err := json.Unmarshal(entry, &st); err != nil {
			skipped++
			continue
		}
		if !validStackEntry(st) {
			skipped++
			continue
		}
		if len(st.Services) == 0 {
			st.Services = nil
		}
		valid = append(valid, st)
	}

	return Index{
		Version: ver,
		Stacks:  valid,
	}, skipped, nil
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
	maj, _, ok := ParseMajorMinor(s)
	if !ok {
		return "", fmt.Errorf("version: %q must be \"major.minor\" (such as %q)", s, IndexVersion)
	}
	if maj != IndexMajor {
		return "", fmt.Errorf("version: %q is not supported (this daemon reads version %d.x)", s, IndexMajor)
	}
	return s, nil
}

func validStackEntry(s IndexStack) bool {
	if src, err := source.ParseStored(s.Source); err != nil || src.Forge() == source.Local {
		return false
	}
	if !stacks.ValidName(s.Name) {
		return false
	}
	maj, _, ok := ParseMajorMinor(s.Version)
	if !ok || maj < 1 {
		return false
	}
	if s.Description != "" && !validLine(s.Description, MaxDescription) {
		return false
	}
	if s.Icon != "" && !ValidSlug(s.Icon) {
		return false
	}
	if len(s.Services) > MaxServices {
		return false
	}
	seen := make(map[string]struct{}, len(s.Services))
	for _, svc := range s.Services {
		if len(svc.Unit) > MaxUnit || !unitRE.MatchString(svc.Unit) {
			return false
		}
		if _, dup := seen[svc.Unit]; dup {
			return false
		}
		seen[svc.Unit] = struct{}{}
		if svc.Label != "" && !validLine(svc.Label, MaxServiceLabel) {
			return false
		}
		if svc.Description != "" && !validLine(svc.Description, MaxDescription) {
			return false
		}
		if svc.Upstream != "" && !validUpstream(svc.Upstream) {
			return false
		}
		if svc.Icon != "" && !ValidSlug(svc.Icon) {
			return false
		}
	}
	return true
}

func validLine(s string, maxBytes int) bool {
	return len(s) <= maxBytes && strings.TrimSpace(s) != "" && plainText(s)
}

func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	})
}

func validUpstream(s string) bool {
	if len(s) > MaxUpstream || !plainText(s) || strings.Contains(s, " ") || !strings.HasPrefix(s, "https://") {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Hostname() != "" && u.User == nil
}
