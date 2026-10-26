package files

import "sync"

// keyedLocker serializes work on one logical object without retaining one
// mutex forever for every path or upload ID ever seen. refs includes both the
// current holder and waiters, so an entry is removed only when nobody can still
// acquire its mutex.
type keyedLocker struct {
	mu      sync.Mutex
	entries map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedLocker) lock(key string) func() {
	k.mu.Lock()
	if k.entries == nil {
		k.entries = make(map[string]*keyedLock)
	}
	entry := k.entries[key]
	if entry == nil {
		entry = &keyedLock{}
		k.entries[key] = entry
	}
	entry.refs++
	k.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		k.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(k.entries, key)
		}
		k.mu.Unlock()
	}
}
