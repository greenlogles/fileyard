package app.fileyard.backup

import app.fileyard.net.ApiException
import app.fileyard.net.ConnectionException

/**
 * Decides whose fault a failed upload is.
 *
 * Only failures that are the photo's own count towards giving up on it. An
 * outage or a full disk fails every photo alike, and counting those would
 * leave out a whole camera roll for good after five bad runs.
 */
class Failures(private val spaceAnswers: () -> Boolean) {
    enum class Verdict { COUNT, TRY_LATER, STOP }

    private var inARow = 0

    fun succeeded() { inARow = 0 }

    fun judge(e: Exception): Verdict {
        val photosOwn = if (e is ApiException) e.status in REFUSALS else e !is ConnectionException
        if (photosOwn) {
            inARow = 0
            return Verdict.COUNT
        }
        // One photo may be hard to send while the next is not, but a server
        // that is gone or keeps failing would only drain the battery.
        return if (++inARow >= MAX_IN_A_ROW || !spaceAnswers()) Verdict.STOP else Verdict.TRY_LATER
    }

    companion object {
        const val MAX_IN_A_ROW = 5
        /** Answers about the file sent: its name, its size, or what is already at its path. */
        private val REFUSALS = setOf(400, 409, 412, 413, 415, 422)
    }
}
