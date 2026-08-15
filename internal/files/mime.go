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
	"txt": "text/plain", "md": "text/markdown", "log": "text/plain",
	"csv": "text/csv", "tsv": "text/tab-separated-values",
	"json": "application/json", "xml": "application/xml", "yaml": "application/yaml",
	"yml": "application/yaml", "toml": "application/toml", "ini": "text/plain",
	"html": "text/html", "htm": "text/html", "css": "text/css",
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

// thumbnailable are the formats decodable in pure Go (SCOPE.md 3a). HEIC and
// camera RAW are absent deliberately: they need libvips or an ffmpeg shell-out,
// which would break the static binary.
var thumbnailable = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true,
	"webp": true, "bmp": true, "tif": true, "tiff": true,
}

// CanThumbnail reports whether a thumbnail can be generated in-process.
func CanThumbnail(ext string) bool { return thumbnailable[ext] }

// directPlayVideo are containers and codecs browsers play without transcoding.
// Everything else lists and downloads but will not play inline; v1 does no
// transcoding (SCOPE.md 4).
var directPlayVideo = map[string]bool{
	"mp4": true, "m4v": true, "webm": true, "ogv": true,
}

var previewableImage = map[string]bool{
	"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true,
	"bmp": true, "svg": true, "ico": true, "avif": true,
}

var previewableText = map[string]bool{
	"txt": true, "md": true, "log": true, "csv": true, "tsv": true,
	"json": true, "xml": true, "yaml": true, "yml": true, "toml": true,
	"ini": true, "conf": true, "html": true, "htm": true, "css": true,
	"js": true, "ts": true, "tsx": true, "jsx": true, "go": true,
	"py": true, "rs": true, "c": true, "h": true, "cpp": true,
	"java": true, "rb": true, "php": true, "sh": true, "sql": true,
}

var previewableAudio = map[string]bool{
	"mp3": true, "m4a": true, "aac": true, "ogg": true,
	"opus": true, "flac": true, "wav": true,
}

// PreviewKind tells the UI which viewer to open: image, video, audio, pdf,
// text, or "" for a file that can only be downloaded.
func PreviewKind(ext string) string {
	switch {
	case previewableImage[ext]:
		return "image"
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
