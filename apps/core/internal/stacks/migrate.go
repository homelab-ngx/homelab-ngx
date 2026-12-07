package stacks

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// MigrateManifest rewrites a legacy version 7 to 15 manifest (in particular
// versions 13 to 15) into a formatted version 1.0 manifest. Route labels stay
// labels, grants move under the grants block, services[].units becomes with,
// ports[].to becomes stack_port, $schema is added, guessed icons and default
// health.units are dropped, and the result is formatted with FormatManifest.
//
// A version 1.x manifest is formatted unchanged. Versions below
// MinBuildVersion (1 to 6) cannot be migrated because they lack nixpkgs and
// use legacy storage or secrets declarations.
func MigrateManifest(data []byte) ([]byte, error) {
	if _, err := ParseManifest(data); err != nil {
		return nil, err
	}
	ver, err := peekManifestVersion(data)
	if err != nil {
		return nil, err
	}
	if ver.isStr {
		return FormatManifest(data)
	}
	if ver.legacy < MinBuildVersion || ver.legacy > legacyManifestMaxVersion {
		return nil, fmt.Errorf("version: %d cannot be migrated to version %q", ver.legacy, ManifestVersion)
	}

	// Decode the raw legacy manifest without normalize() so route labels stay
	// labels regardless of PrivateDomain().
	var l legacyManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}

	rawModel := l.toManifest()
	v1 := v1FromManifest(rawModel, ManifestSchemaURL)
	rawV1, err := json.Marshal(v1)
	if err != nil {
		return nil, fmt.Errorf("encode v1: %w", err)
	}
	formatted, err := FormatManifest(rawV1)
	if err != nil {
		return nil, fmt.Errorf("format v1: %w", err)
	}
	return formatted, nil
}
