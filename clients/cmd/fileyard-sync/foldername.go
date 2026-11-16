package main

import "strings"

// safeFolderName turns a space name into a folder name every platform
// accepts, for the default local path offered when choosing what to sync.
// Windows is the strictest: it refuses these characters, control characters,
// a trailing dot or space, and a few reserved device names.
func safeFolderName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimRight(strings.TrimSpace(b.String()), ". ")
	if out == "" {
		return "Space"
	}
	switch strings.ToUpper(out) {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "LPT1", "LPT2", "LPT3":
		return "Space " + out
	}
	return out
}
