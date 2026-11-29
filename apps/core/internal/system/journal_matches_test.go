package system

import (
	"slices"
	"testing"
)

// A stack's own log is read by matches in the host's journal, not by unit.
func TestJournalArgsReadMatchesInPlaceOfAUnit(t *testing.T) {
	t.Parallel()
	u := logUnit{ID: "samba.stack", Matches: []string{"_SYSTEMD_UNIT=homelab-stack-samba.service", "+", "HOMELAB_STACK=samba"}}
	got := journalArgs(u, GetLogsParams{Priority: 4}, 10)
	want := []string{"--no-pager", "--quiet", "--output=json", "--priority=4", "--reverse", "--lines=11",
		"_SYSTEMD_UNIT=homelab-stack-samba.service", "+", "HOMELAB_STACK=samba"}
	if !slices.Equal(got, want) {
		t.Errorf("args = %q\nwant   %q", got, want)
	}
}
