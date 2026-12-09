package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
)

// The summary reads the host's stored minutes, never the 2 s samples, so
// every figure is as exact as a minute's row:
//
//   - Traffic: a minute's net_rx and net_tx are the average of its 2 s rates,
//     each the difference of the interfaces' byte counters over its interval.
//     The average times 60 s is the minute's bytes. A 2 s interval whose
//     counter went back (an interface reset) has no rate, and the minute's
//     other intervals stand in for it. A minute the daemon did not run for
//     (a reboot, an update) is not stored and its traffic is not counted; a
//     minute it ran for only in part is scaled to the whole minute.
//   - Temperature and power: each stored minute is the average of its 2 s
//     readings, so the p99 is a p99 of minute averages: a spike shorter
//     than a minute is smoothed into its minute.

// statOf is the average and the nearest-rank 99th percentile of vs, which
// it sorts. NaN figures are left out by the caller.
func statOf(vs []float64) MetricsStat {
	if len(vs) == 0 {
		return MetricsStat{Avg: Num(nan), P99: Num(nan)}
	}
	slices.Sort(vs)
	sum := 0.0
	for _, v := range vs {
		sum += v
	}
	rank := int(math.Ceil(0.99 * float64(len(vs))))
	return MetricsStat{Avg: Num(sum / float64(len(vs))), P99: Num(vs[rank-1]), Minutes: len(vs)}
}

// bytesOf adds up minutes of average rates in bytes per second into bytes;
// NaN without any.
func bytesOf(rates []float64) float64 {
	if len(rates) == 0 {
		return nan
	}
	t := 0.0
	for _, r := range rates {
		t += r * 60
	}
	return t
}

// Summary totals the host's traffic and averages its temperature and power
// over a range of stored minutes.
func (m *Metrics) Summary(ctx context.Context, r MetricsRange) (MetricsSummary, error) {
	span, _, ok := bucketOf(r)
	if !ok {
		return MetricsSummary{}, fmt.Errorf("unknown range %q", r)
	}
	out := MetricsSummary{Range: r}
	cols := [6][]float64{} // net_rx, net_tx, temp_cpu, temp_disk, power_cpu, power_wall
	if m.db != nil {
		rows, err := m.db.db.QueryContext(ctx, `SELECT net_rx, net_tx, temp_cpu, temp_disk, power_cpu, power_wall
			FROM metrics_minute WHERE scope = ? AND ts >= ?`, hostScope, m.now().Add(-span).Unix())
		if err != nil {
			return MetricsSummary{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var v [6]sql.NullFloat64
			if err := rows.Scan(&v[0], &v[1], &v[2], &v[3], &v[4], &v[5]); err != nil {
				return MetricsSummary{}, err
			}
			out.Minutes++
			for i := range v {
				if v[i].Valid && !math.IsNaN(v[i].Float64) {
					cols[i] = append(cols[i], v[i].Float64)
				}
			}
		}
		if err := rows.Err(); err != nil {
			return MetricsSummary{}, err
		}
	}
	out.NetRx, out.NetTx = Num(bytesOf(cols[0])), Num(bytesOf(cols[1]))
	out.TempCPU, out.TempDisk = statOf(cols[2]), statOf(cols[3])
	out.PowerCPU, out.PowerWall = statOf(cols[4]), statOf(cols[5])
	return out, nil
}
