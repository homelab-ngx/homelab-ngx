package stacks

import (
	"testing"

	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
	"homelab-ngx.com/core/internal/sysupdates"
)

// TestReleaseSeed: the rows the release checks migrate have every key this
// package stores.
func TestReleaseSeed(t *testing.T) {
	t.Parallel()
	storetest.SeedHas(t, `SELECT fetched_info FROM stacks`, fetchInfo{})
	storetest.SeedHas(t, `SELECT app_versions FROM stacks`, appVersions{})
	storetest.SeedHas(t, `SELECT app_versions FROM stack_generations`, appVersions{})
	storetest.SeedHas(t, `SELECT own_nixpkgs FROM stack_generations`, []OwnNixpkgs{})
	storetest.SeedHas(t, `SELECT op_prev FROM stacks WHERE op_kind != ''`, store.StackGeneration{})
	storetest.SeedHas(t, `SELECT changes FROM stack_updates`, []sysupdates.UpdateChange{})
}
