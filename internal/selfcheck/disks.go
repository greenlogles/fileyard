package selfcheck

import (
	"context"
	"fmt"
	"strings"

	"github.com/greenlogles/fileyard/internal/disk"
	"github.com/greenlogles/fileyard/internal/storage"
)

// DiskState is a disk FileYard writes to that is running out of space.
type DiskState struct {
	// ID is stable across restarts: "data", or the ID of a space.
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Free  int64      `json:"freeBytes"`
	Total int64      `json:"totalBytes"`
	Level disk.Level `json:"-"`
	Full  bool       `json:"full"`
	// Text says what is wrong and what happens next.
	Text string `json:"text"`
}

// Disks measures the data disk and every other disk a writable space is on.
func (r *Runner) Disks(ctx context.Context) ([]DiskState, error) {
	var out []DiskState
	seen := map[uint64]bool{}
	add := func(id, name, path string) {
		dev, known := disk.Device(path)
		if known && seen[dev] || !known && id != "data" {
			return
		}
		seen[dev] = true
		free, total, err := disk.Free(path)
		if err != nil || total <= 0 {
			return
		}
		out = append(out, newDiskState(id, name, free, total))
	}
	add("data", "The disk with FileYard's data", r.dataDir)

	spaces, err := r.spaces.ListAll(ctx)
	if err != nil {
		return out, fmt.Errorf("list spaces: %w", err)
	}
	for _, sp := range spaces {
		if sp.ReadOnly != "" {
			continue
		}
		backend, err := r.spaces.Backend(ctx, sp.ID)
		if err != nil {
			continue
		}
		if tree, ok := backend.(storage.LocalTree); ok {
			add(sp.ID, fmt.Sprintf("The disk with the space %q", sp.Name), tree.Root())
		}
	}
	return out, nil
}

func newDiskState(id, name string, free, total int64) DiskState {
	d := DiskState{ID: id, Name: name, Free: free, Total: total, Level: disk.LevelOf(free, total)}
	d.Full = d.Level == disk.LevelFull
	left := fmt.Sprintf("%s free of %s", humanBytes(free), humanBytes(total))
	switch d.Level {
	case disk.LevelFull:
		d.Text = fmt.Sprintf("%s is full: %s. Uploads are refused until there is more room. Empty the trash or delete files.", name, left)
	case disk.LevelLow:
		d.Text = fmt.Sprintf("%s is almost full: %s. Uploads stop when less than %s is left.", name, left, humanBytes(disk.Reserve(total)))
	}
	return d
}

// DiskAlerts compares disks with the levels last told to admins. It returns
// the levels to remember and what to tell now: a disk is reported when it gets
// worse, once. It has to gain some room before it can be reported again, or
// one hovering at a threshold would send a message every few minutes.
func DiskAlerts(disks []DiskState, told map[string]disk.Level) (map[string]disk.Level, string) {
	next := map[string]disk.Level{}
	var texts []string
	for _, d := range disks {
		was := told[d.ID]
		switch {
		case d.Level > was:
			texts = append(texts, d.Text)
			next[d.ID] = d.Level
		case d.Level < was && disk.LevelOf(d.Free-d.Free/5, d.Total) >= was:
			next[d.ID] = was
		case d.Level != disk.LevelOK:
			next[d.ID] = d.Level
		}
	}
	return next, strings.Join(texts, "\n\n")
}
