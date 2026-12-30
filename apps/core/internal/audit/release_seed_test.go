package audit

import (
	"testing"

	"homelab-ngx.com/core/internal/llm"
	"homelab-ngx.com/core/internal/store/storetest"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	storetest.SeedHas(t, `SELECT findings FROM security_audit_chunks`, []Finding{})
	storetest.SeedHas(t, `SELECT usage FROM security_audit_chunks`, llm.AnswerUsage{})
}
