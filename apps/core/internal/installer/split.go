package installer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// The split puts app data on a partition of its own: /var is a fixed
// VarSplitBytes, and the rest of the space the install fills becomes an
// unformatted partition that the daemon makes a Cache of at the first boot
// (systemd-repart cannot make bcachefs). It is offered only when that rest is
// at least CacheMinBytes.
const (
	VarSplitBytes = 128 * gib
	CacheMinBytes = 64 * gib
	// TypeCache is the GPT type of the Cache partition: a type of its own,
	// so repart, which matches existing partitions to its definitions by
	// type, never takes another system's Linux partition for it.
	TypeCache = "1287C2BC-3629-490A-8CD8-BB444224481B"
	// CacheLabel is the Cache partition's GPT name.
	CacheLabel = "homelab-cache"
	// systemBytes are the partitions an install makes besides the ESP,
	// /var and the Cache: two roots with their verity (repart.sysinstall.d).
	systemBytes = 2 * (4*gib + 64*mib)
	newESPBytes = 1 * gib
	// splitSlack covers repart's alignment between partitions.
	splitSlack = 16 * mib
)

// Storage is what the install did with the system disk, for the daemon's
// first start (install.json).
type Storage struct {
	Split bool `json:"split"`
}

// splitRoom is the size the Cache would get on d, and whether the split is
// offered: erased, the whole disk; into free space, the free region picked
// (region), or the largest one. newESP says the install makes its own ESP.
func splitRoom(d InstallDisk, erase, newESP bool, region uint64) (uint64, bool) {
	var space uint64
	switch {
	case erase:
		if d.Size > 2*mib {
			space = d.Size - 2*mib
		}
	default:
		for _, f := range d.Free {
			if (region != 0 && f.Start == region) || (region == 0 && f.Size > space) {
				space = f.Size
			}
		}
	}
	need := systemBytes + VarSplitBytes + splitSlack
	if newESP {
		need += newESPBytes
	}
	if space < need+CacheMinBytes {
		return 0, false
	}
	return space - need, true
}

// writeSplit turns the definitions copied into dir into the split's: /var a
// fixed VarSplitBytes, and the Cache partition, unformatted, after it with
// the rest.
func writeSplit(dir string) error {
	p := filepath.Join(dir, "30-var.conf")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.HasPrefix(l, "SizeMinBytes=") || strings.HasPrefix(l, "SizeMaxBytes=") {
			continue
		}
		out = append(out, l)
	}
	out = append(out, "SizeMinBytes=128G", "SizeMaxBytes=128G")
	if err := os.WriteFile(p, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	cache := "# The split's Cache: the rest of the space, left unformatted. The daemon\n" +
		"# makes it a bcachefs Cache at the first boot.\n" +
		"[Partition]\nType=" + strings.ToLower(TypeCache) + "\nLabel=" + CacheLabel + "\nSizeMinBytes=64G\n"
	return os.WriteFile(filepath.Join(dir, "40-cache.conf"), []byte(cache), 0o644)
}

// ReadStorage is what install.json at path says about the system disk;
// nothing on a host that has none.
func ReadStorage(path string) Storage {
	var in struct {
		Storage Storage `json:"storage"`
	}
	b, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(b, &in)
	}
	return in.Storage
}
