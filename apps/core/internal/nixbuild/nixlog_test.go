package nixbuild

import (
	"slices"
	"testing"
	"time"
)

// feed applies nix's lines in order and returns the readable log.
func feed(n *nixLog, at time.Time, lines ...string) []string {
	var out []string
	for i, l := range lines {
		ev, ok := parseNixEvent(l)
		if !ok {
			out = append(out, l)
			continue
		}
		out = append(out, n.apply(ev, at.Add(time.Duration(i)*time.Second))...)
	}
	return out
}

// The lines are nix 2.35's, shortened to the fields read.
func TestNixLogFollowsABuild(t *testing.T) {
	const hash = "/nix/store/q9ng7zh9kwld1x8hfa4lk2188qnfc48p-"
	at := time.Unix(1000, 0)
	n := &nixLog{}
	log := feed(n, at,
		`@nix {"action":"msg","level":3,"msg":"these 2 derivations will be built:"}`,
		`@nix {"action":"msg","level":3,"msg":"these 3 paths will be fetched (97.4 MiB download, 413.5 MiB unpacked):"}`,
		`@nix {"action":"msg","level":4,"msg":"not shown without --verbose"}`,
		`@nix {"action":"start","id":19,"level":0,"parent":0,"text":"","type":102}`,
		`@nix {"action":"start","id":20,"level":0,"parent":0,"text":"","type":104}`,
		`@nix {"action":"start","id":21,"level":0,"parent":0,"text":"","type":103}`,
		`@nix {"action":"result","fields":[100,1000],"id":19,"type":106}`,
		`@nix {"action":"result","fields":[101,400],"id":19,"type":106}`,
		`@nix {"action":"start","fields":["`+hash+`glibc-2.42","https://cache.nixos.org","local"],"id":30,"level":3,"text":"copying path '`+hash+`glibc-2.42' from 'https://cache.nixos.org'","type":100}`,
		`@nix {"action":"result","fields":[600,600],"id":30,"type":105}`,
		`@nix {"action":"stop","id":30}`,
		`@nix {"action":"start","fields":["`+hash+`bash-5.3","https://cache.nixos.org","local"],"id":31,"level":3,"text":"copying path '`+hash+`bash-5.3' from 'https://cache.nixos.org'","type":100}`,
		`@nix {"action":"result","fields":[150,400],"id":31,"type":105}`,
		`@nix {"action":"result","fields":[1,3,1,0],"id":21,"type":105}`,
		`@nix {"action":"start","fields":["`+hash+`hub-0.8.4.drv","",1,1],"id":22,"level":3,"text":"building '`+hash+`hub-0.8.4.drv'","type":105}`,
		`@nix {"action":"result","fields":[0,1,1,0],"id":20,"type":105}`,
		`@nix {"action":"result","fields":["buildPhase"],"id":22,"type":104}`,
		`@nix {"action":"result","fields":["\u001b[1mcompiling\u001b[0m"],"id":22,"type":101}`,
		`@nix {"action":"start","id":99,"level":6,"name":"FileTransferAttempt","payload":{},"type":10113}`,
	)
	want := []string{
		"these 2 derivations will be built:",
		"these 3 paths will be fetched (97.4 MiB download, 413.5 MiB unpacked):",
		"copying path '" + hash + "glibc-2.42' from 'https://cache.nixos.org'",
		"copying path '" + hash + "bash-5.3' from 'https://cache.nixos.org'",
		"building '" + hash + "hub-0.8.4.drv'",
		"hub-0.8.4> compiling",
	}
	if !slices.Equal(log, want) {
		t.Errorf("log = %q\nwant %q", log, want)
	}
	v := n.view()
	if v.Built != 0 || v.ToBuild != 2 || v.Fetched != 1 || v.ToFetch != 3 || v.Fetching != 1 {
		t.Errorf("counts = %+v", v)
	}
	if v.FetchedBytes != 750 || v.ToFetchBytes != 1000 {
		t.Errorf("bytes = %d of %d, want 750 of 1000", v.FetchedBytes, v.ToFetchBytes)
	}
	if len(v.Building) != 1 || v.Building[0].Name != "hub-0.8.4" || v.Building[0].Phase != "buildPhase" || !v.Building[0].StartedAt.Equal(at.Add(14*time.Second)) {
		t.Errorf("building = %+v", v.Building)
	}

	// nix's own total lags a finished build; the plan it printed holds.
	feed(n, at, `@nix {"action":"stop","id":22}`, `@nix {"action":"result","fields":[1,2,0,0],"id":20,"type":105}`)
	if v := n.view(); v.Built != 1 || v.ToBuild != 2 || len(v.Building) != 0 {
		t.Errorf("after one build = %+v", v)
	}
}

func TestNixLogKeepsErrorsAndPlainLines(t *testing.T) {
	n := &nixLog{}
	log := feed(n, time.Unix(0, 0),
		"warning: not an event",
		`@nix {"action":"msg","level":0,"msg":"\u001b[31;1merror:\u001b[0m builder for 'x.drv' failed with exit code 1;\n       last 1 log lines:\n       > boom"}`,
		`@nix {not json`,
	)
	want := []string{"warning: not an event", "error: builder for 'x.drv' failed with exit code 1;", "       last 1 log lines:", "       > boom", `@nix {not json`}
	if !slices.Equal(log, want) {
		t.Errorf("log = %q\nwant %q", log, want)
	}
	if got := n.errorText(); got != "error: builder for 'x.drv' failed with exit code 1;\n       last 1 log lines:\n       > boom" {
		t.Errorf("errorText = %q", got)
	}
	if v := n.view(); v.ToBuild != 0 || v.Building == nil {
		t.Errorf("an idle build = %+v", v)
	}
}
