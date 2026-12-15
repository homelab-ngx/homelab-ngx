package jobs

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	// maxPayloadBytes caps persisted structured job metadata so raw request
	// bodies or large blobs can never enter the jobs table.
	maxPayloadBytes = 16 << 10
	maxErrorBytes   = 4 << 10
	maxDetailBytes  = 512
	redactedMarker  = "[redacted]"
)

// forbiddenPayloadTokens matches key names that indicate credentials, secrets,
// or raw request bodies. Checked against lowercased keys after stripping
// separators (-, _, .).
var forbiddenPayloadTokens = []string{
	"password",
	"passwd",
	"passphrase",
	"secret",
	"token",
	"apikey",
	"accesskey",
	"accountkey",
	"applicationkey",
	"appkey",
	"secretkey",
	"privatekey",
	"encryptionkey",
	"signingkey",
	"masterkey",
	"clientsecret",
	"b2key",
	"s3key",
	"awssecret",
	"credential",
	"authorization",
	"cookie",
	"session",
	"authkey",
	"rawbody",
	"requestbody",
	"httpbody",
	"sshkey",
	"agekey",
	"pem",
	"bearer",
}

// forbiddenExactPayloadKeys matches exact lowercased keys that indicate raw
// HTTP payloads or secret containers.
var forbiddenExactPayloadKeys = map[string]bool{
	"body":        true,
	"raw":         true,
	"headers":     true,
	"env":         true,
	"environment": true,
	"variables":   true,
	"secrets":     true,
	"key":         true,
	"keys":        true,
	"pass":        true,
	"pw":          true,
	"pwd":         true,
	"auth":        true,
	"creds":       true,
	"credentials": true,
}

var (
	rePEMBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+PRIVATE KEY-----.*?-----END [A-Z0-9 ]+PRIVATE KEY-----`)
	reAuthHdr  = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*)(bearer|basic)\s+[^\s,;'"` + "`" + `]+`)
	reBearer   = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reBasic    = regexp.MustCompile(`(?i)\b(basic\s+)[A-Za-z0-9+/=]{8,}`)
	reURLCreds = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@:]+:[^/\s@]+)@`)
	reKeyVal   = regexp.MustCompile(`(?i)\b((?:[a-z0-9_.-]*(?:password|passwd|passphrase|secret|token|api_?key|access_?key|account_?key|application_?key|app_?key|secret_?key|private_?key|encryption_?key|signing_?key|master_?key|auth_?key|cookie))["']?\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|` + "`[^`]*`" + `|[^\s,;'"` + "`" + `]+)`)
	reAgeKey   = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Z]+`)
	reKnownTok = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{16,}|github_pat_[A-Za-z0-9_]{16,}|tskey-[A-Za-z0-9-]+|sk-[A-Za-z0-9_-]{16,})\b`)
)

// RedactText scrubs credentials, tokens, URL userinfo, and private key blocks
// from human-readable text before it is persisted in Jobs.
func RedactText(s string) string {
	if s == "" {
		return ""
	}
	s = rePEMBlock.ReplaceAllString(s, redactedMarker)
	s = reAuthHdr.ReplaceAllString(s, "${1}${2} "+redactedMarker)
	s = reBearer.ReplaceAllString(s, "${1}"+redactedMarker)
	s = reBasic.ReplaceAllString(s, "${1}"+redactedMarker)
	s = reURLCreds.ReplaceAllString(s, "${1}"+redactedMarker+"@")
	s = reKeyVal.ReplaceAllString(s, "${1}"+redactedMarker)
	s = reAgeKey.ReplaceAllString(s, redactedMarker)
	s = reKnownTok.ReplaceAllString(s, redactedMarker)
	return s
}

// RedactKnown replaces any known secret values in s with [redacted] in addition
// to running RedactText.
func RedactKnown(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, redactedMarker)
		}
	}
	return RedactText(s)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

// SanitizePath validates and cleans a relative dashboard or API path, removing
// any query parameters whose names look sensitive. Non-relative paths (such as
// external URLs that could carry credentials) are discarded.
func SanitizePath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return ""
	}
	if u.RawQuery != "" {
		q := u.Query()
		changed := false
		for k := range q {
			if isForbiddenKey(k) {
				q.Del(k)
				changed = true
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	return RedactText(u.String())
}

// SanitizePayload validates and encodes structured job parameters. It rejects
// credential keys, raw request body containers, and oversized payloads, and
// redacts secret-looking strings in values.
func SanitizePayload(m map[string]any) (string, error) {
	return SanitizePayloadAllowed(m, nil)
}

// SanitizePayloadAllowed validates and encodes structured job parameters while
// enforcing an optional per-action key allowlist. When allowedKeys is non-nil,
// every top-level key in m must appear in allowedKeys (an empty non-nil slice
// rejects all fields). Known secrets, when provided, are scrubbed from string
// values in addition to pattern redaction.
func SanitizePayloadAllowed(m map[string]any, allowedKeys []string, secrets ...string) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	if allowedKeys != nil {
		allowed := make(map[string]bool, len(allowedKeys))
		for _, k := range allowedKeys {
			allowed[k] = true
		}
		for k := range m {
			if !allowed[k] {
				return "", fmt.Errorf("%w: field %q is not allowed for this action", ErrPayloadUnsafe, k)
			}
		}
	}
	cleaned, err := sanitizeMap(m, 0, secrets)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(cleaned)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(b) > maxPayloadBytes {
		return "", fmt.Errorf("%w: payload exceeds %d bytes", ErrPayloadUnsafe, maxPayloadBytes)
	}
	return string(b), nil
}

func sanitizeMap(m map[string]any, depth int, secrets []string) (map[string]any, error) {
	if depth > 6 {
		return nil, fmt.Errorf("%w: payload nested too deeply", ErrPayloadUnsafe)
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if isForbiddenKey(k) {
			return nil, fmt.Errorf("%w: forbidden key %q", ErrPayloadUnsafe, k)
		}
		sv, err := sanitizeValue(v, depth+1, secrets)
		if err != nil {
			return nil, err
		}
		out[k] = sv
	}
	return out, nil
}

func sanitizeValue(v any, depth int, secrets []string) (any, error) {
	switch x := v.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return x, nil
	case string:
		return RedactKnown(x, secrets...), nil
	case []string:
		cp := make([]string, len(x))
		for i, s := range x {
			cp[i] = RedactKnown(s, secrets...)
		}
		return cp, nil
	case []any:
		cp := make([]any, len(x))
		for i, item := range x {
			sv, err := sanitizeValue(item, depth+1, secrets)
			if err != nil {
				return nil, err
			}
			cp[i] = sv
		}
		return cp, nil
	case map[string]any:
		return sanitizeMap(x, depth+1, secrets)
	default:
		// Re-marshal structs or typed slices into plain JSON values so every nested
		// key is checked against the forbidden key list.
		b, err := json.Marshal(x)
		if err != nil {
			return nil, fmt.Errorf("%w: unsupported payload value: %v", ErrInvalid, err)
		}
		var decoded any
		if err := json.Unmarshal(b, &decoded); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return sanitizeValue(decoded, depth+1, secrets)
	}
}

func isForbiddenKey(k string) bool {
	lower := strings.ToLower(strings.TrimSpace(k))
	if forbiddenExactPayloadKeys[lower] {
		return true
	}
	norm := strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(lower)
	for _, tok := range forbiddenPayloadTokens {
		if strings.Contains(norm, tok) {
			return true
		}
	}
	return false
}
