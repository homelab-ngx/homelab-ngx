package jobs

import (
	"testing"

	"homelab-ngx.com/core/internal/store/storetest"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	storetest.SeedHas(t, `SELECT locks_json FROM jobs WHERE id = 1`, []Lock{})
}
