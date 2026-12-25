package app.fileyard.backup

import androidx.work.Data
import androidx.work.WorkInfo
import androidx.work.workDataOf

/** How much of what is on the phone now, in the chosen folders, is on the server. */
data class BackupCoverage(val backedUp: Int, val onPhone: Int)

/** A backup that has been asked for and is not finished. */
sealed interface BackupStatus {
    /** Asked for with "Back up now", and held until its network condition is met. */
    data object Waiting : BackupStatus
    /** Running, but still finding out what there is to send. */
    data object Looking : BackupStatus
    /** Item [current] of the [total] this run has to go through. */
    data class Sending(val current: Int, val total: Int, val name: String, val coverage: BackupCoverage) : BackupStatus

    companion object {
        private const val KEY_DONE = "done"
        private const val KEY_TOTAL = "total"
        private const val KEY_NAME = "name"
        private const val KEY_BACKED_UP = "backedUp"
        private const val KEY_ON_PHONE = "onPhone"

        fun dataOf(p: BackupRunner.Progress): Data = workDataOf(
            KEY_DONE to p.done,
            KEY_TOTAL to p.total,
            KEY_NAME to p.name,
            KEY_BACKED_UP to p.coverage.backedUp,
            KEY_ON_PHONE to p.coverage.onPhone,
        )

        /**
         * Null when no backup is under way. A [periodic] run that is merely
         * enqueued is not one: it always is, between runs.
         */
        fun of(periodic: Run?, once: Run?): BackupStatus? {
            val running = listOfNotNull(once, periodic).filter { it.state == WorkInfo.State.RUNNING }
            if (running.isNotEmpty()) return running.firstNotNullOfOrNull { sending(it.progress) } ?: Looking
            return if (once != null && !once.state.isFinished) Waiting else null
        }

        private fun sending(d: Data): Sending? {
            val total = d.getInt(KEY_TOTAL, 0)
            if (total == 0) return null
            return Sending(
                current = d.getInt(KEY_DONE, 0) + 1,
                total = total,
                name = d.getString(KEY_NAME).orEmpty(),
                coverage = BackupCoverage(d.getInt(KEY_BACKED_UP, 0), d.getInt(KEY_ON_PHONE, 0)),
            )
        }
    }

    /** The parts of a [WorkInfo] that matter here. */
    data class Run(val state: WorkInfo.State, val progress: Data)
}
