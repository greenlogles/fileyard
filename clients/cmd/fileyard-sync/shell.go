package main

import (
	"github.com/greenlogles/fileyard/clients/shellsock"
	"github.com/greenlogles/fileyard/clients/vfs"
)

// Resolve implements shellsock.Backend. The deepest matching mount wins, so a
// mount nested inside another's folder answers for its own files.
func (d *daemon) Resolve(abs string) (shellsock.Target, bool) {
	d.mu.Lock()
	mounts := make([]string, 0, len(d.cfg.Mounts))
	ids := make([]string, 0, len(d.cfg.Mounts))
	for _, m := range d.cfg.Mounts {
		mounts = append(mounts, m.LocalPath)
		ids = append(ids, m.ID)
	}
	d.mu.Unlock()

	best := -1
	var bestRel string
	for i, root := range mounts {
		rel, ok := shellsock.RelPath(root, abs)
		if !ok {
			continue
		}
		if best < 0 || len(root) > len(mounts[best]) {
			best, bestRel = i, rel
		}
	}
	if best < 0 {
		return shellsock.Target{}, false
	}

	d.runMu.Lock()
	r, ok := d.runners[ids[best]]
	var volume vfs.Volume
	if ok {
		volume = r.volume
	}
	d.runMu.Unlock()
	if volume == nil {
		return shellsock.Target{}, false
	}

	var canPin bool
	if capable, ok := volume.(interface{ Capabilities() vfs.Capabilities }); ok {
		canPin = capable.Capabilities().Pinning
	}
	return shellsock.Target{Volume: volume, Rel: bestRel, CanPin: canPin}, true
}
