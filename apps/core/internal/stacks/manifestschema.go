package stacks

import _ "embed"

// ManifestSchema is the JSON Schema of a version 1.x homelab-stack.json, for
// editors: field docs, completion and early marks. ValidateManifest stays the
// authority; the schema leaves out the rules that span fields.
//
//go:embed manifest.schema.json
var ManifestSchema []byte
