package marketplace

import (
	"testing"

	"homelab-ngx.com/core/internal/store/storetest"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	// The listings are read again from the source; the rest is what says so.
	storetest.SeedHas(t, `SELECT index_json FROM marketplaces WHERE id = 9`, cache{}, "stacks[].listing")
}
