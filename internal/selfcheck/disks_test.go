package selfcheck

import (
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/disk"
)

func TestDiskAlertsTellOncePerStep(t *testing.T) {
	const gb = int64(1) << 30
	const total = 1000 * gb // warns below 10 GB, refuses below 0.5 GB
	told := map[string]disk.Level{}
	for i, step := range []struct {
		free int64
		want string
	}{
		{50 * gb, ""},
		{9 * gb, "almost full"},
		{8 * gb, ""},
		{gb / 4, "is full"},
		{gb / 4, ""},
		{gb * 55 / 100, ""}, // hovering just above the reserve
		{gb / 4, ""},
		{8 * gb, ""}, // better, but still low
		{gb / 4, "is full"},
		{50 * gb, ""},
		{9 * gb, "almost full"},
	} {
		var text string
		told, text = DiskAlerts([]DiskState{newDiskState("data", "The disk", step.free, total)}, told)
		if (text == "") != (step.want == "") || !strings.Contains(text, step.want) {
			t.Errorf("step %d (%d free): told %q, want %q", i, step.free, text, step.want)
		}
	}
}
