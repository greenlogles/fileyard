package disk

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"testing"
)

func TestLevels(t *testing.T) {
	const mb, gb = int64(1) << 20, int64(1) << 30
	tests := []struct {
		free, total int64
		want        Level
	}{
		{0, 0, LevelOK}, // could not be measured
		{20 * gb, 1000 * gb, LevelOK},
		{9 * gb, 1000 * gb, LevelLow},
		{511 * mb, 1000 * gb, LevelFull},
		// A small disk scales both, or half of it could not be used.
		{200 * mb, gb, LevelOK},
		{90 * mb, gb, LevelLow},
		{50 * mb, gb, LevelFull},
	}
	for _, tt := range tests {
		if got := LevelOf(tt.free, tt.total); got != tt.want {
			t.Errorf("LevelOf(%d, %d) = %d, want %d", tt.free, tt.total, got, tt.want)
		}
	}
}

func TestGuard(t *testing.T) {
	free := int64(10 << 30)
	g := Guard{Measure: func(string) (int64, int64, error) { return free, 100 << 30, nil }}
	if err := g.Check("", 9<<30); err != nil {
		t.Errorf("a write that fits was refused: %v", err)
	}
	if err := g.Check("", 10<<30-1); !IsFull(err) {
		t.Errorf("a write into the reserve = %v, want full", err)
	}
	failing := Guard{Measure: func(string) (int64, int64, error) { return 0, 0, errors.New("no") }}
	if err := failing.Check("", 1<<40); err != nil {
		t.Errorf("an unmeasurable disk refused a write: %v", err)
	}

	// A stream is stopped soon after the disk fills up.
	r := g.Reader("", io.LimitReader(zeros{}, 1<<30))
	if _, err := io.CopyN(io.Discard, r, 20<<20); err != nil {
		t.Fatal(err)
	}
	free = 0
	n, err := io.Copy(io.Discard, r)
	if !IsFull(err) || n > 2*checkEvery {
		t.Errorf("read %d more bytes, then %v; want to stop within %d", n, err, 2*checkEvery)
	}
}

func TestIsFull(t *testing.T) {
	if !IsFull(fmt.Errorf("write: %w", syscall.ENOSPC)) {
		t.Error("ENOSPC is not recognised")
	}
	if IsFull(errors.New("no space left")) || IsFull(nil) {
		t.Error("an unrelated error is taken for a full disk")
	}
	if strings.Contains(ErrFull.Error(), "/") {
		t.Error("the message shown to users names a path")
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
