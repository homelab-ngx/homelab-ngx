package nixbuild

import (
	"fmt"
	"strings"
	"testing"
)

func TestBuildLog(t *testing.T) {
	t.Parallel()

	var empty BuildLog
	if got := empty.String(); got != "" {
		t.Fatalf("empty log = %q", got)
	}

	var small BuildLog
	small.Line("step 1")
	small.Line("step 2")
	if got := small.String(); got != "step 1\nstep 2\n" {
		t.Fatalf("small log = %q", got)
	}

	// Filling head and part of tail without exceeding maxBuildLog drops nothing.
	var mid BuildLog
	mid.Line("head-first")
	mid.Line(strings.Repeat("a", maxBuildLog/2-len("head-first\n")-1))
	mid.Line("tail-last")
	got := mid.String()
	if strings.Contains(got, "bytes left out") {
		t.Fatalf("within-cap log unexpectedly dropped bytes")
	}
	if !strings.HasPrefix(got, "head-first\n") || !strings.HasSuffix(got, "tail-last\n") {
		t.Fatalf("within-cap log lost head or tail")
	}

	// Exceeding maxBuildLog keeps head, drops middle on a line boundary, and keeps newest tail.
	var big BuildLog
	pad := strings.Repeat("x", 1024)
	big.Line("HEAD-MARKER-" + pad[:1011]) // 1024 bytes with '\n'
	for i := range 400 {
		big.Line(fmt.Sprintf("%03d-%s", i, pad[:1019]))
	}
	tailLine := fmt.Sprintf("TAIL-MARKER-%s", pad[:1011])
	big.Line(tailLine)
	out := big.String()
	if !strings.HasPrefix(out, "HEAD-MARKER-") {
		t.Fatalf("capped log lost head: %.40q", out)
	}
	if !strings.HasSuffix(out, tailLine+"\n") {
		t.Fatalf("capped log lost tail: %q", out[max(0, len(out)-40):])
	}
	if !strings.Contains(out, "[… ") || !strings.Contains(out, " bytes left out …]\n") {
		t.Fatalf("capped log missing drop marker")
	}
	if len(out) > maxBuildLog+64 {
		t.Fatalf("capped log grew too large: %d > %d", len(out), maxBuildLog+64)
	}
}
