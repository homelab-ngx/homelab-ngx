package memprofile

import (
	"context"
	"time"
)

// History reads the host's stored memory use. *metrics.Metrics is one.
type History interface {
	// HostMemoryQuantile is the q quantile (nearest rank) of the host's
	// stored minutes of memory in use over the last span, and how many
	// minutes it read.
	HostMemoryQuantile(ctx context.Context, span time.Duration, q float64) (bytes float64, minutes int, err error)
}

const (
	// workingSpan and workingQuantile pick the working set from history.
	workingSpan     = 7 * 24 * time.Hour
	workingQuantile = 0.95
	// minHistory is the history the percentile needs; with less the
	// working set is estimated from now.
	minHistory = 24 * 60
)

// Floor is the memory the spare figure leaves for spikes, the kernel and a
// healthy page cache: 2 GiB or a quarter of RAM, whichever is more.
func Floor(total int64) int64 { return max(2*gib, total/4) }

// SpareRAM is the RAM the host can lend: what is left of total once the
// working set and the floor are taken, never below 0.
func SpareRAM(total, workingSet int64) int64 {
	return max(0, total-workingSet-Floor(total))
}

// estimateWorkingSet stands in for the percentile before a day of history:
// what cannot be dropped now with a quarter on top, and at least 35% of RAM.
func estimateWorkingSet(m meminfo) int64 {
	return max(m.nonReclaimable()*5/4, m.Total*35/100)
}

// spareOf works out the spare figure from history, or from now when the
// history is short or unreadable.
func spareOf(ctx context.Context, h History, m meminfo) MemorySpare {
	s := MemorySpare{Total: m.Total, Floor: Floor(m.Total), Source: FromEstimate}
	s.WorkingSet = estimateWorkingSet(m)
	if h != nil {
		if v, n, err := h.HostMemoryQuantile(ctx, workingSpan, workingQuantile); err == nil && n >= minHistory && v > 0 {
			s.WorkingSet, s.Source = int64(v), FromHistory
		}
	}
	s.Spare = SpareRAM(m.Total, s.WorkingSet)
	return s
}
