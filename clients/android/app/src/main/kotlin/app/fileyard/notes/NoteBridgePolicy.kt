package app.fileyard.notes

/**
 * What the note editor's page may ask the app to send on its behalf.
 *
 * The page runs in a WebView and the app attaches its token to what it
 * forwards, so this list is the whole of the page's authority: reading and
 * writing files in the one space the note belongs to, name search, and the
 * resumable-upload calls an image insert uses. Nothing under /api/me, admin,
 * shares or deletion is reachable, whatever the page says.
 */
object NoteBridgePolicy {
    private val forwarded = setOf("if-match", "if-none-match", "content-type", "upload-offset")
    private val idPattern = Regex("^[A-Za-z0-9_-]{1,128}$")

    /** [path] is the decoded-or-encoded path without the query string. */
    fun allowed(method: String, path: String, spaceId: String): Boolean {
        if (!path.startsWith("/")) return false
        val segs = path.substring(1).split('/')
        if (segs.any { it.isEmpty() || it == "." || it == ".." || it.contains('%') || it.contains('\\') }) return false
        fun inSpace(vararg leaf: String) =
            segs.size == 4 && segs[0] == "api" && segs[1] == "spaces" && segs[2] == spaceId && segs[3] in leaf
        fun upload(vararg tail: String) =
            segs.size == 3 + tail.size && segs[0] == "api" && segs[1] == "uploads" &&
                idPattern.matches(segs[2]) && segs.drop(3) == tail.toList()
        return when (method.uppercase()) {
            "GET" -> inSpace("file", "files", "thumb") || segs == listOf("api", "search")
            "PUT" -> inSpace("file")
            "POST" -> inSpace("folder", "uploads") || upload("complete")
            "PATCH" -> upload()
            else -> false
        }
    }

    /** Request headers the page may set; everything else, cookies included, is dropped. */
    fun forwardable(headers: Map<String, String>): Map<String, String> =
        headers.filterKeys { it.lowercase() in forwarded }

    /** Only these leave the app for another app's browser. */
    fun isExternalLink(url: String): Boolean {
        val lower = url.trim().lowercase()
        return lower.startsWith("https://") || lower.startsWith("http://") || lower.startsWith("mailto:")
    }
}
