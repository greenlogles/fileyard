//go:build !linux

package snapshot

// Snapshot history is read through Linux's .zfs control directory; elsewhere
// it is reported as absent rather than guessed at.
func zfsMountpoint(string) (string, bool) { return "", false }
