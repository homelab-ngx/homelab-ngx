package nixbuild

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestACollectionWaitsForBuildsAndBuildsForIt(t *testing.T) {
	t.Parallel()
	g := NewStoreGate(time.Millisecond)
	started, finish := make(chan struct{}), make(chan struct{})
	var runs atomic.Int32
	collect := func() {
		runs.Add(1)
		started <- struct{}{}
		<-finish
	}
	release := g.Hold()
	g.request(collect)
	g.request(collect)
	select {
	case <-started:
		t.Fatal("collected while a build ran")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	<-started
	held := make(chan struct{})
	go func() { defer g.Hold()(); close(held) }()
	select {
	case <-held:
		t.Fatal("a build started during the collection")
	case <-time.After(50 * time.Millisecond):
	}
	finish <- struct{}{}
	<-held
	time.Sleep(50 * time.Millisecond)
	if n := runs.Load(); n != 1 || g.busy() {
		t.Errorf("runs = %d, busy = %v; two requests before the run are one run", n, g.busy())
	}
}
