package settings

import (
	"testing"
	"time"
)

func TestValidateRescanInterval(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"15m", 15 * time.Minute, true},
		{"1h", time.Hour, true},
		{"1m", time.Minute, true},
		{"30s", 0, false},   // below the floor
		{"5000h", 0, false}, // above the ceiling
		{"soon", 0, false},
		{"", 0, false},
		{"-1h", 0, false},
	}
	for _, tt := range tests {
		got, err := ValidateRescanInterval(tt.in)
		if (err == nil) != tt.ok {
			t.Errorf("ValidateRescanInterval(%q) error = %v, want ok=%v", tt.in, err, tt.ok)
			continue
		}
		if tt.ok && got != tt.want {
			t.Errorf("ValidateRescanInterval(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
