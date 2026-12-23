package backup

import (
	"sync"
	"time"
)

// meterWindow smooths over restic sending its data in packs of 16 MB.
const meterWindow = 10

// Meter turns byte counts into a total and a current speed.
type Meter struct {
	mu      sync.Mutex
	first   time.Time
	total   int64
	seconds [meterWindow]struct{ at, n int64 }
}

func (m *Meter) Add(now time.Time, n int64) {
	if n <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.first.IsZero() {
		m.first = now
	}
	m.total += n
	b := &m.seconds[now.Unix()%meterWindow]
	if b.at != now.Unix() {
		b.at, b.n = now.Unix(), 0
	}
	b.n += n
}

// Read returns the total and the bytes per second over the last few seconds.
func (m *Meter) Read(now time.Time) (total, speed int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, b := range m.seconds {
		if age := now.Unix() - b.at; age >= 0 && age < meterWindow {
			n += b.n
		}
	}
	// The current second has only partly passed.
	span := float64(meterWindow-1) + float64(now.Nanosecond())/1e9
	span = min(span, max(1, now.Sub(m.first).Seconds()))
	return m.total, int64(float64(n) / span)
}

// watchSent reports what a process sends, twice a second, until the returned
// function is called. It only observes: when the system cannot say, nothing is
// reported and the process runs as it would have. A connection that closes
// takes its last moment uncounted.
func watchSent(pid int, sent func(n int64)) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		seen := map[uint32]uint64{}
		tick := time.NewTicker(time.Second / 2)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
			}
			now, err := sentBytes(pid)
			if err != nil {
				return
			}
			var n uint64
			for id, total := range now {
				if total > seen[id] {
					n += total - seen[id]
				}
			}
			seen = now
			sent(int64(n))
		}
	}()
	return func() { close(quit); <-done }
}
