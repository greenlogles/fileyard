package vfs

import (
	"path"
	"strings"
)

// IsExcludedName is the fixed local-exclude set, derived from Nextcloud's
// shipped sync-exclude.lst. These are browser partial downloads, application
// lock/backup files, OS metadata, and other synchronizer internals -- none is
// a useful shared document. In particular, Firefox writes "report.pdf.part"
// and Chromium writes "report.pdf.crdownload" until a download completes.
// Uploading either can preserve incomplete data or create a spurious conflict.
//
// This deliberately does not exclude generic *.tmp: unlike these conventional
// transient names, .tmp is often an intentional file in source trees and
// application data. Each backend settles unknown temporary names instead.
func IsExcludedName(rel string) bool {
	name := strings.ToLower(path.Base(rel))
	if strings.HasPrefix(name, "~$") || strings.HasPrefix(name, ".~lock.") ||
		strings.HasPrefix(name, "._") || strings.HasPrefix(name, ".trash-") ||
		strings.HasPrefix(name, "fuse_hidden") || strings.HasPrefix(name, "nfs") ||
		strings.HasPrefix(name, ".synkron.") ||
		(strings.HasPrefix(name, "~") && strings.HasSuffix(name, ".tmp")) ||
		isVimSwap(name) {
		return true
	}
	if strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".part") ||
		strings.HasSuffix(name, ".filepart") || strings.HasSuffix(name, ".crdownload") ||
		strings.HasSuffix(name, ".idlk") || strings.HasSuffix(name, ".prlock") ||
		strings.HasSuffix(name, ".dwl") || strings.HasSuffix(name, ".dwl2") ||
		strings.HasSuffix(name, "~lock~") || strings.HasSuffix(name, ".kate-swp") ||
		strings.HasSuffix(name, ".unison") || strings.HasSuffix(name, ".textclipping") {
		return true
	}
	switch name {
	case ".ds_store", "thumbs.db", "photothumb.db", "desktop.ini",
		"system volume information", ".temporaryitems", ".trashes",
		".documentrevisions-v100", ".fseventd", ".apdisk", ".spotlight-v100",
		".directory", ".sync.ffs_db", "symform", "symform-store",
		".stfolder", ".stignore", ".stversions", "my saved places.":
		return true
	}
	return strings.HasPrefix(name, ".gnucash.tmp-")
}

func isVimSwap(name string) bool {
	ext := path.Ext(name)
	return strings.HasPrefix(name, ".") && len(ext) == 4 && strings.HasPrefix(ext, ".sw")
}
