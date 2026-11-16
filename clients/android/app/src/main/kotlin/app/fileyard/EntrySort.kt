package app.fileyard

import app.fileyard.net.Entry
import java.time.OffsetDateTime

enum class SortBy { NAME, SIZE, MODIFIED }

/**
 * Orders a folder listing the way the web UI does: folders first whatever the
 * key, then by [by]. Names compare case-insensitively with digit runs as
 * numbers, so IMG_2 comes before IMG_10.
 *
 * Ties fall back to the name, so that sorting by size in a folder of equally
 * sized files is still a stable, predictable order rather than the server's.
 */
fun sortEntries(entries: List<Entry>, by: SortBy, descending: Boolean): List<Entry> {
    val byName = Comparator<Entry> { a, b -> naturalCompare(a.name, b.name) }
    val key: Comparator<Entry> = when (by) {
        SortBy.NAME -> byName
        SortBy.SIZE -> compareBy<Entry> { it.size }.then(byName)
        SortBy.MODIFIED -> compareBy<Entry> { modMillis(it.modTime) }.then(byName)
    }
    val ordered = if (descending) key.reversed() else key
    return entries.sortedWith(compareByDescending<Entry> { it.isDir }.then(ordered))
}

// Parsed rather than compared as text: the server's RFC 3339 drops trailing
// zeros from the fraction, so "…:05Z" and "…:05.5Z" do not order as strings.
private fun modMillis(s: String): Long =
    runCatching { OffsetDateTime.parse(s).toInstant().toEpochMilli() }.getOrDefault(Long.MIN_VALUE)

internal fun naturalCompare(a: String, b: String): Int {
    var i = 0
    var j = 0
    while (i < a.length && j < b.length) {
        val ca = a[i]
        val cb = b[j]
        if (ca.isDigit() && cb.isDigit()) {
            val si = i
            val sj = j
            while (i < a.length && a[i].isDigit()) i++
            while (j < b.length && b[j].isDigit()) j++
            val na = a.substring(si, i).trimStart('0')
            val nb = b.substring(sj, j).trimStart('0')
            if (na.length != nb.length) return na.length - nb.length
            val c = na.compareTo(nb)
            if (c != 0) return c
        } else {
            val c = ca.lowercaseChar().compareTo(cb.lowercaseChar())
            if (c != 0) return c
            i++
            j++
        }
    }
    return (a.length - i) - (b.length - j)
}
