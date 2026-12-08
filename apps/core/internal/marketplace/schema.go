package marketplace

import _ "embed"

// IndexSchema is the JSON Schema of a version 1.x homelab-marketplace.json.
// ParseIndex stays the authority on the host.
//
//go:embed marketplace.schema.json
var IndexSchema []byte
