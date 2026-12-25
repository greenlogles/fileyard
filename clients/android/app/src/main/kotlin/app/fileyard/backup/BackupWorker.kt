package app.fileyard.backup

import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.content.pm.ServiceInfo
import android.os.Build
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.ForegroundInfo
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.withContext
import app.fileyard.Prefs
import app.fileyard.net.FileYardClient
import java.util.concurrent.TimeUnit

/**
 * Runs the backup, under the operating system's rules rather than the app's.
 *
 * A background upload on modern Android is not a thread the app keeps running:
 * the process is killed whenever the OS wants the memory, and a job is deferred
 * until its constraints hold. So the work is expressed as constraints and left
 * to WorkManager, and everything below is written to survive being stopped
 * halfway -- which is the ordinary case, not the exception.
 */
class BackupWorker(context: Context, params: WorkerParameters) :
    CoroutineWorker(context, params) {

    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val prefs = Prefs(applicationContext)
        if (!prefs.signedIn || !prefs.backupEnabled) return@withContext Result.success()

        // The scheduled run and "Back up now" are separate jobs, and both start
        // the moment Wi-Fi returns. Two at once share each item's upload session:
        // one completes it, and the other counts a failure against that photo.
        if (!running.tryLock()) return@withContext Result.success()
        try {
            backUp(prefs)
        } finally {
            running.unlock()
        }
    }

    private suspend fun backUp(prefs: Prefs): Result {
        setForeground(notification("Backing up", "Looking for new photos"))

        val client = FileYardClient(prefs.serverUrl, prefs.token)
        val runner = BackupRunner(applicationContext, prefs, client)
        return try {
            val outcome = runner.run(
                onMoving = { m ->
                    setProgressAsync(BackupStatus.dataOf(m))
                    setForegroundAsync(
                        notification("Moving files on the server", "${m.done + 1} of ${m.total}", m.done, m.total)
                    )
                },
                onProgress = { p ->
                    setProgressAsync(BackupStatus.dataOf(p))
                    setForegroundAsync(
                        notification("Backing up", "${p.done + 1} of ${p.total}: ${p.name}", p.done, p.total)
                    )
                },
                stopped = { isStopped },
                retryGivenUp = inputData.getBoolean(KEY_RETRY, false),
            )

            prefs.lastRun = describe(outcome)
            when {
                outcome.fatal != null -> {
                    // Nothing a retry fixes. Turning backup off is deliberate:
                    // it puts the reason on the home screen instead of leaving
                    // a switch that says "on" above a backup that never runs.
                    prefs.backupEnabled = false
                    Result.failure()
                }
                // Failures are retried on the next run, not by an immediate
                // retry here: the common cause is the network going away, and
                // the constraint system is already the thing that waits for it.
                else -> Result.success()
            }
        } catch (e: Exception) {
            prefs.lastRun = "Failed: ${e.message}"
            Result.retry()
        } finally {
            runner.close()
        }
    }

    private fun describe(o: BackupRunner.Outcome): String {
        if (o.fatal != null) return "Stopped: ${o.fatal}"

        val parts = buildList {
            o.rearranged?.let {
                if (it.moved > 0) add("Moved ${it.moved} file${s(it.moved)} on the server")
                if (it.missing > 0) add("${it.missing} not found where they were put")
                if (it.failed > 0) add("${it.failed} could not be moved")
            }
            if (o.uploaded > 0) add("Backed up ${o.uploaded} item${s(o.uploaded)}")
            // Named as what it was -- a check, not a transfer.
            if (o.settled > 0) add("${o.settled} already on the server")
            // The one that ended the run is explained below, not counted as a failed photo.
            val failed = if (o.interrupted != null) o.failed - 1 else o.failed
            if (failed > 0) add("$failed failed")
            if (o.givenUp > 0) add("${o.givenUp} left out after failing ${BackupQueue.MAX_ATTEMPTS} times (Back up now tries again)")
        }
        val done = parts.joinToString(", ")
        return when {
            o.interrupted != null -> listOf(done, "Stopped early: ${o.interrupted}. The next backup carries on.")
                .filter { it.isNotEmpty() }.joinToString(". ")
            else -> done.ifEmpty { "Up to date" }
        }
    }

    private fun s(n: Int) = if (n == 1) "" else "s"

    private fun notification(
        title: String,
        text: String,
        progress: Int = 0,
        total: Int = 0,
    ): ForegroundInfo {
        val manager = applicationContext.getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(
            NotificationChannel(CHANNEL, "Backup", NotificationManager.IMPORTANCE_LOW)
        )

        val builder = android.app.Notification.Builder(applicationContext, CHANNEL)
            .setContentTitle(title)
            .setContentText(text)
            .setSmallIcon(android.R.drawable.stat_sys_upload)
            .setOngoing(true)
        if (total > 0) builder.setProgress(total, progress, false)

        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            ForegroundInfo(NOTIFICATION_ID, builder.build(), ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            ForegroundInfo(NOTIFICATION_ID, builder.build())
        }
    }

    companion object {
        private const val CHANNEL = "backup"
        private const val NOTIFICATION_ID = 1
        private const val PERIODIC = "backup-periodic"
        private const val ONCE = "backup-now"
        private const val KEY_RETRY = "retryGivenUp"
        private val running = Mutex()

        /**
         * Schedules the recurring backup, or cancels it.
         *
         * Fifteen minutes is WorkManager's floor for periodic work, and in
         * practice the OS will run it a good deal less often than that. That is
         * the honest ceiling on how fresh a background backup can be, and the
         * UI says so rather than implying photos appear instantly.
         */
        fun schedule(context: Context, prefs: Prefs) {
            val wm = WorkManager.getInstance(context)
            if (!prefs.backupEnabled || !prefs.signedIn) {
                wm.cancelUniqueWork(PERIODIC)
                return
            }

            val constraints = Constraints.Builder()
                .setRequiredNetworkType(
                    if (prefs.wifiOnly) NetworkType.UNMETERED else NetworkType.CONNECTED
                )
                .setRequiresBatteryNotLow(true)
                .build()

            wm.enqueueUniquePeriodicWork(
                PERIODIC,
                // REPLACE, not KEEP: the constraints are built from settings the
                // user just changed, and KEEP would leave a run still waiting
                // for wifi after they turned wifi-only off.
                ExistingPeriodicWorkPolicy.UPDATE,
                PeriodicWorkRequestBuilder<BackupWorker>(15, TimeUnit.MINUTES)
                    .setConstraints(constraints)
                    .build(),
            )
        }

        /** The backup under way, if any, whichever way it was started. */
        fun status(context: Context): Flow<BackupStatus?> {
            val wm = WorkManager.getInstance(context)
            fun runs(name: String) = wm.getWorkInfosForUniqueWorkFlow(name)
                .map { infos -> infos.firstOrNull()?.let { BackupStatus.Run(it.state, it.progress) } }
            return combine(runs(PERIODIC), runs(ONCE), BackupStatus::of).distinctUntilChanged()
        }

        /** Runs a backup now, at the user's request, including the photos given up on. */
        fun runNow(context: Context, prefs: Prefs) {
            WorkManager.getInstance(context).enqueueUniqueWork(
                ONCE,
                ExistingWorkPolicy.KEEP,
                OneTimeWorkRequestBuilder<BackupWorker>()
                    .setInputData(workDataOf(KEY_RETRY to true))
                    .setConstraints(
                        Constraints.Builder()
                            .setRequiredNetworkType(
                                if (prefs.wifiOnly) NetworkType.UNMETERED else NetworkType.CONNECTED
                            )
                            .build()
                    )
                    .build(),
            )
        }
    }
}
