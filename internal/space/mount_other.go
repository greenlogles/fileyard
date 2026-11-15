//go:build !linux && !darwin

package space

// mountReadOnly cannot tell here. A write to a read-only mount still fails in
// the kernel; the space just does not say so in advance.
func mountReadOnly(string) bool { return false }

// treeWritable cannot tell here either; an unwritable folder fails when its
// backend is opened.
func treeWritable(string) bool { return true }
