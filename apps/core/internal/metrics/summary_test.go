package metrics

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
)

func TestStatOfIsAverageAndNearestRankP99(t *testing.T) {
	t.Parallel()
	seq := func(n int) []float64 {
		vs := make([]float64, n)
		for i := range vs {
			vs[n-1-i] = float64(i + 1) // reversed: statOf sorts
		}
		return vs
	}
	for _, c := range []struct {
		n        int
		avg, p99 float64
	}{
		{1, 1, 1},      // one minute is its own p99
		{50, 25.5, 50}, // under 100 minutes the p99 is the highest
		{100, 50.5, 99},
		{1440, 720.5, 1426}, // a day of minutes: 14 minutes exceed it
	} {
		s := statOf(seq(c.n))
		near(t, "avg", float64(s.Avg), c.avg)
		if float64(s.P99) != c.p99 || s.Minutes != c.n {
			t.Errorf("n=%d: p99 = %v over %d minutes, want %v", c.n, s.P99, s.Minutes, c.p99)
		}
	}
	if s := statOf(nil); !math.IsNaN(float64(s.Avg)) || !math.IsNaN(float64(s.P99)) || s.Minutes != 0 {
		t.Errorf("no readings = %+v", s)
	}
}

// The total of a range is the interfaces' counters' difference, read back
// from the stored minutes; an interval whose counter went back is filled
// with the rest of its minute's average.
func TestTrafficTotalIsTheCountersDifference(t *testing.T) {
	t.Parallel()
	h := newFakeHost(t)
	ctx := context.Background()
	db, err := OpenDB(ctx, filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := New(h.paths, oneStack{}, db, nil)
	start := time.Now().Truncate(time.Minute).Add(-10 * time.Minute)
	now := start.Add(-2 * time.Second) // the first reading, which has no rate
	m.now = func() time.Time { return now }

	var cpu, net uint64 = 0, 1_000_000
	var want float64
	var resetMinute []float64  // the second minute's increments but the reset's
	for i := 0; i <= 60; i++ { // two whole minutes of 2 s ticks after the first reading
		cpu += 80_000
		step := uint64(1000 + 37*i*i) // uneven traffic
		switch {
		case i == 0:
		case i == 45: // the counters start again from 0 (an interface reset)
			net = step
		default:
			net += step
			if i <= 30 {
				want += float64(step)
			} else {
				resetMinute = append(resetMinute, float64(step))
			}
		}
		h.set(state{hostCPU: cpu, hostNet: net, memAvailKB: 12000000})
		m.tick(ctx)
		now = now.Add(2 * time.Second)
	}
	m.flushMinute(ctx)
	sum := 0.0
	for _, s := range resetMinute {
		sum += s
	}
	want += sum / float64(len(resetMinute)) * 30

	s, err := m.Summary(ctx, Range24h)
	if err != nil {
		t.Fatal(err)
	}
	if s.Minutes != 2 {
		t.Fatalf("minutes = %d", s.Minutes)
	}
	near(t, "bytes received", float64(s.NetRx), want)
	near(t, "bytes sent (half in the fake)", float64(s.NetTx), want/2)
}

func TestSummaryOfStoredMinutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := OpenDB(ctx, filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Now().Truncate(time.Minute)
	m := New(DefaultPaths(), nil, db, nil)
	m.now = func() time.Time { return now }

	row := func(ago time.Duration, rx, temp, wall float64) {
		t.Helper()
		p := emptyPoint()
		p[figNetRx], p[figTempCPU], p[figPowerWall] = rx, temp, wall
		// A stack's row is not the host's.
		st := emptyPoint()
		st[figNetRx], st[figTempCPU] = 1e9, 99
		if err := db.write(ctx, now.Add(-ago), map[string]point{hostScope: p, "immich": st}, ""); err != nil {
			t.Fatal(err)
		}
	}
	row(25*time.Hour, 1e6, 90, 90) // before the 24 hours
	row(3*time.Minute, 100, 40, 20)
	row(2*time.Minute, 200, 50, nan) // the meter was away
	row(1*time.Minute, nan, 60, 30)  // so was the network

	s, err := m.Summary(ctx, Range24h)
	if err != nil {
		t.Fatal(err)
	}
	if s.Range != Range24h || s.Minutes != 3 {
		t.Errorf("range %s, %d minutes", s.Range, s.Minutes)
	}
	near(t, "received", float64(s.NetRx), 300*60)
	near(t, "temp avg", float64(s.TempCPU.Avg), 50)
	near(t, "temp p99", float64(s.TempCPU.P99), 60)
	near(t, "wall avg", float64(s.PowerWall.Avg), 25)
	if s.TempCPU.Minutes != 3 || s.PowerWall.Minutes != 2 {
		t.Errorf("minutes with readings: temp %d, wall %d", s.TempCPU.Minutes, s.PowerWall.Minutes)
	}
	if !math.IsNaN(float64(s.NetTx)) || !math.IsNaN(float64(s.PowerCPU.Avg)) {
		t.Errorf("a figure with no readings is %v, %v", s.NetTx, s.PowerCPU.Avg)
	}
	month, _ := m.Summary(ctx, Range30d)
	if month.Minutes != 4 {
		t.Errorf("30 days: %d minutes", month.Minutes)
	}
}

func TestSummaryAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := OpenDB(ctx, filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Now().Truncate(time.Minute)
	m := New(DefaultPaths(), nil, db, nil)
	m.now = func() time.Time { return now }
	p := emptyPoint()
	p[figNetTx], p[figTempCPU] = 1000, 41.26
	if err := db.write(ctx, now.Add(-time.Hour), map[string]point{hostScope: p}, ""); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	NewHTTP(m).Register(httpx.APIs{Operator: httpx.NewAPI(mux, "t", "1")})

	get := func(path string) (int, map[string]any) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	code, body := get("/api/metrics/summary?range=7d")
	if code != 200 {
		t.Fatalf("status %d: %v", code, body)
	}
	if body["range"] != "7d" || body["minutes"] != 1.0 || body["net_tx"] != 60000.0 || body["net_rx"] != nil {
		t.Errorf("body = %v", body)
	}
	temp, _ := body["temp_cpu"].(map[string]any)
	if temp["avg"] != 41.3 || temp["p99"] != 41.3 || temp["minutes"] != 1.0 {
		t.Errorf("temp_cpu = %v", temp)
	}
	if wall, _ := body["power_wall"].(map[string]any); wall["avg"] != nil || wall["p99"] != nil || wall["minutes"] != 0.0 {
		t.Errorf("power_wall without readings = %v", wall)
	}
	for _, path := range []string{"/api/metrics/summary?range=1y", "/api/metrics/summary"} {
		if code, _ := get(path); code < 400 || code >= 500 {
			t.Errorf("%s: status %d", path, code)
		}
	}
}
