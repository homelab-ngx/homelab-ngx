package bcachefs

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// FSErrors is the sum of a filesystem's error counters: the errors section
// of the superblock, read through one member device. Each entry counts how
// often an inconsistency of one kind was found.
func (c *Client) FSErrors(ctx context.Context, device string) (uint64, error) {
	res, err := c.r.Run(ctx, cmdrunner.Cmd{Module: "storage", Name: "bcachefs",
		Args: []string{"show-super", "-f", "errors,errors_v2", device}})
	if err != nil {
		return 0, err
	}
	return parseSuperErrors(res.Stdout), nil
}

var (
	errorsSectionRE = regexp.MustCompile(`^errors(_v2)? \(size \d+\):`)
	// An entry: the error's name (or "(unknown error N)"), its count, then
	// when it last happened.
	errorEntryRE = regexp.MustCompile(`^\s+(.+?)\s+(\d+)(\s|$)`)
)

// parseSuperErrors sums the counts of the errors section show-super prints.
func parseSuperErrors(out string) uint64 {
	var total uint64
	in := false
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if errorsSectionRE.MatchString(line) {
			in = true
			continue
		}
		if !in {
			continue
		}
		m := errorEntryRE.FindStringSubmatch(line)
		if m == nil {
			// A blank line or the next section ends it.
			in = false
			continue
		}
		if n, err := strconv.ParseUint(m[2], 10, 64); err == nil {
			total += n
		}
	}
	return total
}

// MemberErrors are one member's I/O error counters, from
// /sys/fs/bcachefs/<uuid>/dev-N/io_errors.
type MemberErrors struct {
	Dev   string // the member's folder, such as dev-0
	Name  string // its block device, such as sda; "" when sysfs does not link it
	Label string // its label, such as hdd.hdd1
	Total uint64 // read, write and checksum errors since the filesystem was made
}

// IOErrors reads the I/O error counters of a mounted filesystem's members.
// A filesystem that is not mounted has no folder and no members.
func (c *Client) IOErrors(uuid string) ([]MemberErrors, error) {
	dirs, err := filepath.Glob(filepath.Join(c.sysfs, uuid, "dev-*"))
	if err != nil {
		return nil, err
	}
	var out []MemberErrors
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, "io_errors"))
		if err != nil {
			continue
		}
		m := MemberErrors{Dev: filepath.Base(d), Total: parseIOErrors(string(b))}
		if target, err := os.Readlink(filepath.Join(d, "block")); err == nil {
			m.Name = filepath.Base(target)
		}
		if l, err := os.ReadFile(filepath.Join(d, "label")); err == nil {
			m.Label = strings.TrimSpace(string(l))
		}
		out = append(out, m)
	}
	return out, nil
}

// parseIOErrors sums the first section of io_errors, the counts since the
// filesystem was made; the second counts since the last reset.
//
//	IO errors since filesystem creation
//	  read:    0
//	  write:   0
//	  checksum:0
//	IO errors since 8 y ago
//	  ...
func parseIOErrors(s string) uint64 {
	var total uint64
	sections := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "IO errors") {
			sections++
			continue
		}
		if sections != 1 {
			continue
		}
		_, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64); err == nil {
			total += n
		}
	}
	return total
}
