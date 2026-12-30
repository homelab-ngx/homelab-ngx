package stacks

import (
	"maps"
	"slices"

	"homelab-ngx.com/core/internal/nixbuild"
)

type Wrapper = nixbuild.Wrapper
type HostModule = nixbuild.HostModule
type GPU = nixbuild.GPU

const (
	BaseModuleFile = nixbuild.BaseModuleFile
	WrapperSystem  = nixbuild.WrapperSystem
	BaseSystem     = nixbuild.BaseSystem
	lockFile       = nixbuild.LockFile
)

var BaseModule = nixbuild.BaseModule

func HostTimeZone() string { return nixbuild.HostTimeZone() }

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
