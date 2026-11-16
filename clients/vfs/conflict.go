package vfs

import (
	"fmt"
	"path"
	"strings"
	"time"
)

// LocalConflictName picks a free name beside rel for a local file that has to
// make way for the server's: "report (conflicted copy 2026-11-16).pdf", then
// "... 2).pdf" and so on. Worded like the server's own forks
// (internal/files.ConflictSuffix) so the user meets one convention whichever
// side noticed the clash. exists reports whether a candidate is taken.
func LocalConflictName(rel string, when time.Time, exists func(string) bool) string {
	dir, base := path.Split(rel)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" { // a dotfile such as ".env": keep it whole
		stem, ext = base, ""
	}
	stamp := when.Format("2006-01-02")
	for n := 1; ; n++ {
		suffix := fmt.Sprintf(" (conflicted copy %s)", stamp)
		if n > 1 {
			suffix = fmt.Sprintf(" (conflicted copy %s %d)", stamp, n)
		}
		candidate := dir + stem + suffix + ext
		if !exists(candidate) {
			return candidate
		}
	}
}
