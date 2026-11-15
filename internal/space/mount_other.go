//go:build !linux && !darwin

package space

// mountReadOnly cannot tell here. A write to a read-only mount still fails in
// the kernel; the space just does not say so in advance.
func mountReadOnly(string) bool { return false }
