package marketplace

import (
	"testing"
	"time"
)

func TestParseIndexDropsPrivateAddressHosts(t *testing.T) {
	idx, skipped, err := ParseIndex([]byte(`{"version":"2.0","stacks":[
		{"source":"git+https://192.168.1.1/o/r"},
		{"source":"git+https://127.0.0.1/o/r"},
		{"source":"git+https://[::1]/o/r"},
		{"source":"git+https://100.64.1.2/o/r"},
		{"source":"git+https://8.8.8.8/o/r"},
		{"source":"git+https://git.example.org/o/r"}]}`), testMarket)
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 4 || len(idx.Stacks) != 2 {
		t.Fatalf("skipped %d, kept %+v", skipped, idx.Stacks)
	}
}

func TestNextFetchedTry(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	ok := cache{Stacks: []cachedStack{{Source: "github:o/a"}, {Source: "github:o/b", Problem: ProblemInvalidManifest}}}
	if got := nextFetchedTry(ok, now); !got.Equal(now.Add(refreshInterval)) {
		t.Errorf("all read: next try %v, want in a day", got.Sub(now))
	}
	failed := cache{Stacks: append(ok.Stacks, cachedStack{Source: "github:o/c", Problem: ProblemFetchFailed})}
	if got := nextFetchedTry(failed, now); !got.Equal(now.Add(slowRetryInterval)) {
		t.Errorf("a fetch failed: next try %v, want in an hour", got.Sub(now))
	}
}
