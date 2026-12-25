package app.fileyard.backup

/**
 * What a photo is called in the space.
 *
 * Pure, and free of `android.*`, so the rules below are tested rather than
 * asserted.
 */
object Naming {
    /** The directory part of a path, empty at the root. */
    fun folderOf(path: String): String = path.substringBeforeLast('/', "")

    /**
     * Strips what the server would reject or what travels badly.
     *
     * `vfs.CleanPath` refuses separators, NUL and control characters outright,
     * so a file whose name contains one would fail on upload with an error the
     * user can do nothing about. Replacing is better than refusing here --
     * the point is to get their photo onto the server.
     */
    fun sanitize(name: String): String {
        val cleaned = name.map { c ->
            when {
                c == '/' || c == '\\' -> '_'
                c.code < 0x20 || c.code == 0x7f -> '_'
                else -> c
            }
        }.joinToString("").trim().trimEnd('.')
        return cleaned.ifEmpty { "unnamed" }
    }

    /**
     * A name not already taken by something else.
     *
     * Two photos genuinely called `IMG_0001.jpg` in the same month happen --
     * two cameras, or a counter that wrapped -- and the server would let the
     * second overwrite the first without a word. [taken] is the set of names
     * already in that folder; a name in it with the *same* size is treated as
     * this same file arriving twice and keeps its name, so a re-run after a
     * reinstall settles instead of duplicating.
     */
    fun uniqueName(name: String, size: Long, taken: Map<String, Long>): String {
        val existing = taken[name] ?: return name
        if (existing == size) return name

        val stem = name.substringBeforeLast('.', name)
        val ext = name.substringAfterLast('.', "")
        var n = 2
        while (true) {
            val candidate = if (ext.isEmpty()) "$stem ($n)" else "$stem ($n).$ext"
            val clash = taken[candidate]
            if (clash == null || clash == size) return candidate
            n++
        }
    }

    /** A name nothing has, not even a file of the same size: two files must not become one. */
    fun freeName(name: String, taken: Map<String, Long>): String = uniqueName(name, Long.MIN_VALUE, taken)
}
