package system

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"homelab-ngx.com/core/internal/config"
)

// StackUnit is a stack's service unit as the Logs page reads it.
type StackUnit struct {
	// Name is the host's name for it, "<stack>-<unit>".
	Name string
	// Unit is its name inside the stack.
	Unit string
	// JournalDir is the stack's persistent journal on the host.
	JournalDir string
	// StorageUnavailable is the label of the unmounted array holding this stack's state, if any.
	StorageUnavailable string
	// Label is what the picker shows; "" is the name in title case.
	Label string
	// Matches are journalctl matches in the host's journal, read in place
	// of Unit: the log of a stack as a whole.
	Matches []string
}

// BackupUnit is the unit a backup's runs are logged under.
type BackupUnit struct {
	// Name is the backup's name.
	Name string
	Unit string
}

// StackUnits lists the stacks' service units and the backups' units.
type StackUnits interface {
	LogUnits(ctx context.Context) []StackUnit
	BackupLogUnits(ctx context.Context) []BackupUnit
}

// ExtraCoreUnits is optionally implemented alongside StackUnits to add
// runtime-enabled core units (such as homelab-cloudflared.service) to the
// Logs page without listing inactive optional units.
type ExtraCoreUnits interface {
	CoreLogUnits(ctx context.Context) []string
}

// logUnit is one entry of the Logs page's unit list and where its journal is.
type logUnit struct {
	ID                 string
	Label              string
	Group              LogViewerUnitGroup
	Unit               string
	JournalDir         string // empty: the host journal
	StorageUnavailable string
	// Matches, when set, are journalctl matches read in place of Unit.
	Matches []string
}

// logUnits lists every core unit, backup job and stack unit for the Logs page
// picker: grouped in that order, sorted by label within a group.
func (s *System) logUnits(ctx context.Context, snap *config.Snapshot) []logUnit {
	var stackUnits []StackUnit
	var backupUnits []BackupUnit
	var extraCore []string
	if s.stacks != nil {
		stackUnits = s.stacks.LogUnits(ctx)
		backupUnits = s.stacks.BackupLogUnits(ctx)
		if ex, ok := s.stacks.(ExtraCoreUnits); ok {
			extraCore = ex.CoreLogUnits(ctx)
		}
	}
	return logViewerUnits(snap, extraCore, backupUnits, stackUnits)
}

func logViewerUnits(snap *config.Snapshot, extraCore []string, backupUnits []BackupUnit, stackUnits []StackUnit) []logUnit {
	coreNames := slices.Clone(snap.Nix.CoreServices)
	for _, u := range extraCore {
		if u != "" && !slices.Contains(coreNames, u) {
			coreNames = append(coreNames, u)
		}
	}
	units := make([]logUnit, 0, len(coreNames)+len(backupUnits)+len(stackUnits))
	add := func(g LogViewerUnitGroup, entries []logUnit) {
		slices.SortStableFunc(entries, func(a, b logUnit) int { return cmp.Compare(a.Label, b.Label) })
		for _, e := range entries {
			e.Group = g
			units = append(units, e)
		}
	}
	host := func(names []string) []logUnit {
		out := make([]logUnit, 0, len(names))
		for _, unit := range names {
			id := strings.TrimSuffix(unit, ".service")
			out = append(out, logUnit{ID: id, Label: titleCase(id), Unit: unit})
		}
		return out
	}
	backups := make([]logUnit, 0, len(backupUnits))
	for _, b := range backupUnits {
		backups = append(backups, logUnit{ID: strings.TrimSuffix(b.Unit, ".service"), Label: b.Name, Unit: b.Unit})
	}
	stacks := make([]logUnit, 0, len(stackUnits))
	for _, u := range stackUnits {
		id := strings.TrimSuffix(u.Name, ".service")
		label := u.Label
		if label == "" {
			label = titleCase(id)
		}
		stacks = append(stacks, logUnit{ID: id, Label: label, Unit: u.Unit, JournalDir: u.JournalDir, StorageUnavailable: u.StorageUnavailable, Matches: u.Matches})
	}
	add(LogViewerUnitGroupCore, host(coreNames))
	add(LogViewerUnitGroupBackup, backups)
	add(LogViewerUnitGroupStack, stacks)
	return units
}

// titleCase turns a kebab/snake-case name into title case:
// "immich-server" -> "Immich Server", "b2_backup_appdata" -> "B2 Backup Appdata".
func titleCase(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}
