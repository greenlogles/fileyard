package snapshot

// FakeMountpoint makes Find treat mount as the mountpoint of a ZFS dataset
// holding every path beneath it. It exists for tests in other packages,
// which cannot create a dataset; the returned function restores the real
// lookup.
func FakeMountpoint(mount string) (restore func()) {
	prev := mountpointOf
	mountpointOf = func(string) (string, bool) { return mount, true }
	return func() { mountpointOf = prev }
}
