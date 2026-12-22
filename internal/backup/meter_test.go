package backup

import (
	"testing"
	"time"
)

func TestMeter(t *testing.T) {
	var m Meter
	at := time.Unix(1_000_000, 500_000_000)
	if total, speed := m.Read(at); total != 0 || speed != 0 {
		t.Errorf("unused meter = %d, %d", total, speed)
	}
	for i := range 30 {
		m.Add(at.Add(time.Duration(i)*time.Second), 1000)
	}
	last := at.Add(29 * time.Second)
	if total, speed := m.Read(last); total != 30_000 || speed < 900 || speed > 1100 {
		t.Errorf("steady 1000 B/s reads as %d bytes at %d B/s", total, speed)
	}
	if total, speed := m.Read(last.Add(time.Minute)); total != 30_000 || speed != 0 {
		t.Errorf("a minute after the last byte: %d bytes at %d B/s", total, speed)
	}
}
