package cfapi

// Settling for locally changed paths. Kept free of Windows-only imports, like
// path.go, so it runs in this package's ordinary test suite.

import (
	"sort"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// settleTick is how often pending paths are re-examined, and settleObservations
// how many consecutive identical observations a file needs before it is
// reported. Together: a file is offered for upload once it has stopped
// changing for about two seconds. Shorter than diskfs's three poll intervals
// because the watcher, not a poll, is what notices the change; the stability
// rule is the same one, for the same downloaders and editors that write under
// a name vfs.IsExcludedName does not recognize.
const (
	settleTick         = time.Second
	settleObservations = 3
)

// observation is the part of a stat that settling compares.
type observation struct {
	size    int64
	modTime time.Time
	isDir   bool
}

type pendingPath struct {
	last  observation
	count int // consecutive ticks that saw last; 0 means not observed yet
}

// settler holds paths the watcher or a close notification reported until
// they stop changing. In memory only, the same as diskfs's pending set: after
// a restart the short delay simply begins again, and Reconcile covers
// anything that changed while the process was not running.
type settler struct {
	mu      sync.Mutex
	pending map[string]*pendingPath
	// reported is what was last emitted per path and not yet confirmed by
	// v.items. Without it a file still waiting on its upload is reported again
	// on every later event -- including the close notification the busy check
	// itself causes on a placeholder.
	reported map[string]observation
}

func newSettler() *settler {
	return &settler{pending: map[string]*pendingPath{}, reported: map[string]observation{}}
}

// observe marks rel as changed, restarting its settling count. Excluded names
// never become pending.
func (s *settler) observe(rel string) {
	if rel == "" || vfs.IsExcludedName(rel) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending[rel] = &pendingPath{}
}

type settled struct {
	rel string
	obs observation
}

// tick examines every pending path once and returns those that are ready, in
// path order so a folder is reported before what is inside it. stat reports
// false when the path no longer exists, which drops it: deletes are reported
// by the delete and rename notifications and by Reconcile, not here.
// Directories are ready at once -- a folder has no contents to finish
// writing, and holding it back would only delay its children.
func (s *settler) tick(stat func(rel string) (observation, bool)) []settled {
	s.mu.Lock()
	rels := make([]string, 0, len(s.pending))
	for rel := range s.pending {
		rels = append(rels, rel)
	}
	s.mu.Unlock()
	sort.Strings(rels)

	var ready []settled
	for _, rel := range rels {
		obs, ok := stat(rel)

		s.mu.Lock()
		p, still := s.pending[rel]
		switch {
		case !still:
		case !ok:
			delete(s.pending, rel)
		case obs.isDir:
			delete(s.pending, rel)
			ready = append(ready, settled{rel: rel, obs: obs})
		case p.count == 0 || !sameObservation(p.last, obs):
			p.last, p.count = obs, 1
		default:
			p.count++
			if p.count >= settleObservations {
				delete(s.pending, rel)
				ready = append(ready, settled{rel: rel, obs: obs})
			}
		}
		s.mu.Unlock()
	}
	return ready
}

// firstReport records obs as reported for rel and says whether it is new.
func (s *settler) firstReport(rel string, obs observation) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.reported[rel]; ok && sameObservation(prev, obs) {
		return false
	}
	s.reported[rel] = obs
	return true
}

// settledInItems forgets what was reported for rel once v.items agrees with
// disk, so a later identical-looking edit is reported again.
func (s *settler) settledInItems(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.reported, rel)
}

func (s *settler) pendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

func sameObservation(a, b observation) bool {
	return a.size == b.size && a.isDir == b.isDir && a.modTime.Equal(b.modTime)
}

// localChangeFor decides what a settled path means against what this backend
// last recorded. ok is false when there is nothing to report: a folder
// already tracked, or a file whose size and time still match (the same
// two-second slop handleCloseCompletion and Reconcile allow, because the
// recorded time came from the server and the observed one from NTFS).
func localChangeFor(rel string, obs observation, prev vfs.Item, tracked bool) (vfs.LocalChange, bool) {
	if obs.isDir {
		if tracked {
			return vfs.LocalChange{}, false
		}
		return vfs.LocalChange{Kind: vfs.LocalCreate, Path: rel, IsDir: true}, true
	}
	if tracked {
		diff := prev.ModTime.Sub(obs.modTime)
		if diff < 0 {
			diff = -diff
		}
		if prev.Size == obs.size && diff < 2*time.Second {
			return vfs.LocalChange{}, false
		}
		return vfs.LocalChange{Kind: vfs.LocalModify, Path: rel, ID: prev.ID, ETag: prev.ETag, Size: obs.size}, true
	}
	return vfs.LocalChange{Kind: vfs.LocalCreate, Path: rel, Size: obs.size}, true
}
