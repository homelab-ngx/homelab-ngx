package sysupdates

import (
	"context"
	"errors"

	"homelab-ngx.com/core/internal/tilestatus"
)

// Tiles reports the updates tile: bad when a new image or core did not
// boot and the host fell back, info when an update waits for a reboot or is
// ready to install. A host not on the image has no badge.
func (m *Module) Tiles(ctx context.Context) (map[string]tilestatus.TileStatus, error) {
	st, err := m.ImageStatus(ctx)
	if errors.Is(err, ErrNotImageHost) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]tilestatus.TileStatus{"updates": tile(st)}, nil
}

func tile(st ImageStatus) tilestatus.TileStatus {
	switch {
	case st.FellBackFrom != "" || st.Core.FellBackFrom != "" || st.BootCheck != "":
		return tilestatus.Of(tilestatus.Bad)
	case st.PendingReboot || st.Core.PendingRestart != "" || len(st.Available) > 0 || len(st.Core.Available) > 0 || hasNewerRelease(st):
		return tilestatus.Of(tilestatus.Info)
	}
	return tilestatus.TileStatus{}
}

func hasNewerRelease(st ImageStatus) bool {
	if st.Release.Latest == "" {
		return false
	}
	img := st.Release.Image
	if img == "" {
		img = st.Release.Latest
	}
	if st.Booted != "" && compareVersions(img, st.Booted) > 0 {
		return true
	}
	core := st.Core.Running
	if core == "" {
		core = st.Core.Active
	}
	if core != "" && compareVersions(st.Release.Latest, core) > 0 {
		return true
	}
	return false
}
