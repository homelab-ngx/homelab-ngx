package drafts

import (
	"testing"

	"homelab-ngx.com/core/internal/store/storetest"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	storetest.SeedHas(t, `SELECT check_result FROM stack_drafts`, DraftCheck{})
	storetest.SeedHas(t, `SELECT build_result FROM stack_drafts`, DraftBuild{})
}
