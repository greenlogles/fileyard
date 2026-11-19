package files

// MIME and preview classification by extension.
//
// Extension-based rather than content-sniffing on purpose: sniffing means
// reading the head of every file in a listing, which turns one directory
// request into hundreds of opens.

var mimeByExt = map[string]string{
	// images
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png",
	"gif": "image/gif", "webp": "image/webp", "bmp": "image/bmp",
	"tif": "image/tiff", "tiff": "image/tiff", "svg": "image/svg+xml",
	"avif": "image/avif", "heic": "image/heic", "heif": "image/heif",
	"ico": "image/x-icon",

	// Camera RAW. One vendor container per body family, and no registered
	// media type for most of them, so these are the conventional x- names.
	"dng": "image/x-adobe-dng", "cr2": "image/x-canon-cr2",
	"cr3": "image/x-canon-cr3", "nef": "image/x-nikon-nef",
	"nrw": "image/x-nikon-nrw", "arw": "image/x-sony-arw",
	"srf": "image/x-sony-srf", "sr2": "image/x-sony-sr2",
	"orf": "image/x-olympus-orf", "rw2": "image/x-panasonic-rw2",
	"raf": "image/x-fuji-raf", "pef": "image/x-pentax-pef",
	"srw": "image/x-samsung-srw", "3fr": "image/x-hasselblad-3fr",
	"iiq": "image/x-phaseone-iiq", "erf": "image/x-epson-erf",
	"raw": "image/x-panasonic-raw", "rwl": "image/x-leica-rwl",

	// video
	"mp4": "video/mp4", "m4v": "video/mp4", "webm": "video/webm",
	"mkv": "video/x-matroska", "mov": "video/quicktime", "avi": "video/x-msvideo",
	"mpg": "video/mpeg", "mpeg": "video/mpeg", "ogv": "video/ogg",

	// audio
	"mp3": "audio/mpeg", "m4a": "audio/mp4", "aac": "audio/aac",
	"ogg": "audio/ogg", "opus": "audio/opus", "flac": "audio/flac",
	"wav": "audio/wav",

	// documents
	"pdf": "application/pdf", "epub": "application/epub+zip",
	"doc": "application/msword", "xls": "application/vnd.ms-excel",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"odt":  "application/vnd.oasis.opendocument.text",
	"ods":  "application/vnd.oasis.opendocument.spreadsheet",

	// text and code
	"txt": "text/plain", "md": "text/markdown", "markdown": "text/markdown", "log": "text/plain",
	"csv": "text/csv", "tsv": "text/tab-separated-values",
	"json": "application/json", "jsonl": "application/x-ndjson", "xml": "application/xml", "yaml": "application/yaml",
	"yml": "application/yaml", "toml": "application/toml", "ini": "text/plain",
	"html": "text/html", "htm": "text/html", "xhtml": "application/xhtml+xml", "rtf": "application/rtf", "css": "text/css",
	"js": "text/javascript", "ts": "text/typescript", "tsx": "text/typescript",
	"jsx": "text/javascript", "go": "text/x-go", "py": "text/x-python",
	"rs": "text/x-rust", "c": "text/x-c", "h": "text/x-c", "cpp": "text/x-c++",
	"java": "text/x-java", "rb": "text/x-ruby", "php": "text/x-php",
	"sh": "text/x-shellscript", "sql": "text/x-sql", "conf": "text/plain",

	// archives
	"zip": "application/zip", "tar": "application/x-tar",
	"gz": "application/gzip", "bz2": "application/x-bzip2",
	"xz": "application/x-xz", "7z": "application/x-7z-compressed",
	"rar": "application/vnd.rar",
}

// MimeType returns a content type for an extension, defaulting to
// application/octet-stream so an unknown type downloads rather than renders.
func MimeType(ext string) string {
	if m, ok := mimeByExt[ext]; ok {
		return m
	}
	return "application/octet-stream"
}

// thumbnailable are the formats a thumbnail can be produced from without cgo,
// and so without giving up the static binary (SCOPE.md 3a).
//
// The three groups get there by different routes, which is worth knowing when
// adding to this list:
//
//   - The first are decoded outright, by the standard library and x/image.
//   - HEIC is decoded by libheif compiled to WebAssembly and run under wazero.
//     Slow -- around a second for a 12 MP iPhone photo -- but sandboxed and
//     still a single static binary. AVIF is *not* here: that build of libheif
//     decodes HEVC, not AV1.
//   - Camera RAW is never decoded at all. The camera's own JPEG preview is
//     lifted out of the container (internal/thumb/raw.go). Adding a RAW format
//     to this list is only safe if that extractor understands its container.
var thumbnailable = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true,
	"webp": true, "bmp": true, "tif": true, "tiff": true,

	"heic": true, "heif": true,

	"dng": true, "cr2": true, "cr3": true, "nef": true, "nrw": true,
	"arw": true, "srf": true, "sr2": true, "orf": true, "rw2": true,
	"raf": true, "pef": true, "srw": true, "3fr": true, "iiq": true,
	"erf": true, "raw": true, "rwl": true,
}

// browserNativeImage are the image formats a browser renders from the original
// bytes. Everything else that has a thumbnail is previewed from the thumbnail
// instead -- see PreviewKind.
var browserNativeImage = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true,
	"bmp": true, "svg": true, "ico": true, "avif": true,
}

// CanThumbnail reports whether a thumbnail can be generated in-process.
func CanThumbnail(ext string) bool { return thumbnailable[ext] }

// directPlayVideo are containers and codecs browsers play without transcoding.
// Everything else lists and downloads but will not play inline; v1 does no
// transcoding (SCOPE.md 4).
var directPlayVideo = map[string]bool{
	"mp4": true, "m4v": true, "webm": true, "ogv": true,
}

var previewableText = map[string]bool{
	"txt": true, "md": true, "markdown": true, "log": true, "csv": true, "tsv": true,
	"json": true, "jsonl": true, "xml": true, "yaml": true, "yml": true, "toml": true,
	"ini": true, "conf": true, "html": true, "htm": true, "xhtml": true, "rtf": true, "css": true,
	"js": true, "ts": true, "tsx": true, "jsx": true, "go": true,
	"py": true, "rs": true, "c": true, "h": true, "cpp": true,
	"java": true, "rb": true, "php": true, "sh": true, "sql": true,
}

// IsText reports whether an extension denotes a text or source-code format
// FileYard can safely preview and accept from text-only automation surfaces.
func IsText(ext string) bool { return previewableText[ext] }

var previewableAudio = map[string]bool{
	"mp3": true, "m4a": true, "aac": true, "ogg": true,
	"opus": true, "flac": true, "wav": true,
}

// PreviewKind tells the UI which viewer to open: image, video, audio, pdf,
// text, or "" for a file that can only be downloaded.
func PreviewKind(ext string) string {
	switch {
	case browserNativeImage[ext]:
		return "image"
	// A picture the browser cannot open. The server has a thumbnail for it, so
	// the viewer shows that rather than nothing -- a distinct kind, because a
	// client must not point an <img> at the original bytes and get a broken
	// image icon. TIFF is here too: it has always been thumbnailable and no
	// browser renders it, so it has always previewed as a broken image.
	case thumbnailable[ext]:
		return "derived"
	case directPlayVideo[ext]:
		return "video"
	case previewableAudio[ext]:
		return "audio"
	case ext == "pdf":
		return "pdf"
	case previewableText[ext]:
		return "text"
	default:
		return ""
	}
}

// InlineContentType decides how a file may be rendered when opened in the
// browser rather than downloaded. It is an allowlist: only media the browser
// renders without running code in this origin keep their real type. Text and
// source code -- including HTML, JavaScript and CSS -- become text/plain,
// because served with their real type from the app's own origin they would
// satisfy the CSP's script-src 'self' and run against the viewer's session.
// Anything else is refused inline (ok=false) and downloads instead.
//
// SVG keeps its type, because no browser draws an SVG <img> served as
// anything else. It is a script-capable document, so it is only safe with
// the sandbox policy the caller must add (see NeedsSandbox).
func InlineContentType(ext string) (contentType string, ok bool) {
	switch {
	case browserNativeImage[ext], directPlayVideo[ext], previewableAudio[ext], ext == "pdf":
		return MimeType(ext), true
	case previewableText[ext]:
		return "text/plain; charset=utf-8", true
	}
	return "", false
}

// NeedsSandbox reports whether an inline response of this type can carry
// script and must be served with SandboxPolicy. An SVG inside <img> never runs
// script; opened directly, it is a document in this origin unless sandboxed.
func NeedsSandbox(ext string) bool { return ext == "svg" }

// SandboxPolicy is the Content-Security-Policy for NeedsSandbox responses:
// an opaque origin with scripts off, and nothing loaded from anywhere.
const SandboxPolicy = "sandbox; default-src 'none'; style-src 'unsafe-inline'; " +
	"img-src data:; script-src 'none'; frame-ancestors 'none'"

// IsVideoContainer reports whether a file is video the UI should mark as
// present but not directly playable, so the user gets an explanation rather
// than a silently broken player.
func IsVideoContainer(ext string) bool {
	switch ext {
	case "mkv", "avi", "mov", "mpg", "mpeg", "wmv", "flv", "ts", "m2ts":
		return true
	}
	return false
}
