package bcachefs

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// SubvolumeEntry preserves the hierarchy and snapshot parents that the
// default, column-oriented status listing omits.
type SubvolumeEntry struct {
	ID             uint32           `json:"subvolid"`
	Path           string           `json:"path"`
	SnapshotParent string           `json:"snapshot_parent"`
	Children       []SubvolumeEntry `json:"children"`
}

func (c *Client) SubvolumeTree(ctx context.Context, mount string) ([]SubvolumeEntry, error) {
	out, err := c.run(ctx, "bcachefs", "subvolume", "list", "--json", "-R", "--snapshots", mount)
	if err != nil {
		return nil, fmt.Errorf("list subvolumes on %s: %w", mount, err)
	}
	var tree []SubvolumeEntry
	if err := json.Unmarshal([]byte(out), &tree); err != nil {
		return nil, fmt.Errorf("read subvolumes on %s: %w", mount, err)
	}
	if tree == nil {
		return nil, fmt.Errorf("missing subvolume list for %s", mount)
	}
	for _, entry := range tree {
		if entry.ID == 0 || entry.Path == "." || !filepath.IsLocal(entry.Path) || filepath.Clean(entry.Path) != entry.Path || strings.ContainsRune(entry.Path, '\uFFFD') {
			return nil, fmt.Errorf("invalid subvolume entry on %s", mount)
		}
	}
	return tree, nil
}

// Snapshot parents are paths from the filesystem root, or decimal IDs
// when bcachefs cannot resolve the path.
func (e SubvolumeEntry) HasSnapshots(tree []SubvolumeEntry) bool {
	for _, other := range tree {
		if other.SnapshotParent == "/"+e.Path || other.SnapshotParent == strconv.FormatUint(uint64(e.ID), 10) || e.HasSnapshots(other.Children) {
			return true
		}
	}
	return false
}
