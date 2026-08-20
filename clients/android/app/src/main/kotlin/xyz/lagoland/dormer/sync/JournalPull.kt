package xyz.lagoland.dormer.sync

import xyz.lagoland.dormer.net.Change
import xyz.lagoland.dormer.net.ChangeFeed

data class SyncOutcome(val transferred: Int, val conflicts: Int) {
    operator fun plus(other: SyncOutcome) = SyncOutcome(
        transferred + other.transferred, conflicts + other.conflicts,
    )
}

data class JournalResult(val outcome: SyncOutcome, val resyncRequired: Boolean)

/** Android-free cursor discipline, kept separate so interruption is testable on the JVM. */
class JournalPull(
    private val fetch: (Long) -> ChangeFeed,
    private val apply: (Change) -> SyncOutcome,
    private val saveCursor: (Long) -> Unit,
) {
    fun run(initialCursor: Long): JournalResult {
        var cursor = initialCursor
        var outcome = SyncOutcome(0, 0)
        while (true) {
            val feed = fetch(cursor)
            if (feed.resyncRequired) return JournalResult(outcome, true)
            for (change in feed.changes) outcome += apply(change)
            // If apply throws, this is never reached. A restart therefore asks
            // for the same page instead of silently losing its remaining work.
            saveCursor(feed.cursor)
            cursor = feed.cursor
            if (!feed.more) return JournalResult(outcome, false)
        }
    }
}

internal fun relativeMountPath(remoteRoot: String, path: String): String? {
    if (path.isEmpty()) return null
    val root = remoteRoot.trim('/')
    if (root.isEmpty()) return path
    if (path == root) return null
    val prefix = "$root/"
    return if (path.startsWith(prefix)) path.removePrefix(prefix) else null
}
