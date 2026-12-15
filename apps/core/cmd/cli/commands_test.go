package main

import (
	"testing"

	"github.com/urfave/cli/v2"
)

func commandNames(commands []*cli.Command) map[string]bool {
	got := make(map[string]bool)
	for _, command := range commands {
		got[command.Name] = true
	}
	return got
}

func TestOperationalCommandsAreExposed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		group *cli.Command
		want  []string
	}{
		{servicesCmd(), []string{"status", "start", "stop", "restart", "disable", "enable", "logs"}},
		{backupCmd(), []string{"status", "show", "add", "set", "rm", "run", "cancel", "preview", "preview-show", "enable", "disable", "logs", "runs", "run-show", "coverage", "dest"}},
		{destCmd(), []string{"list", "add", "set", "rm", "test", "check", "confirm", "reveal"}},
		{storageCmd(), []string{"mount", "unmount", "usage", "subvolume-create", "subvolume-profile", "subvolume-delete",
			"create", "import", "rename", "pool-add-disk", "pool-remove-disk", "pool-cancel", "pool-delete"}},
		{hostCmd(), []string{"core-services", "version"}},
		{systemCmd(), []string{"reboot", "poweroff", "status", "cancel", "profile"}},
		{updateCmd(), []string{"status", "download", "build", "extension", "image"}},
		{stacksCmd(), []string{"shell", "services", "grants", "fmt"}},
		{jobsCmd(), []string{"list", "show", "follow", "cancel", "retry"}},
		{marketplaceCmd(), []string{"list", "search"}},
	}
	for _, tt := range tests {
		got := commandNames(tt.group.Subcommands)
		for _, name := range tt.want {
			if !got[name] {
				t.Errorf("%s missing %s", tt.group.Name, name)
			}
		}
	}
}
