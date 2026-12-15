package app.fileyard.download

import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.SystemClock
import android.text.format.Formatter
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ForegroundInfo
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.OutOfQuotaPolicy
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import app.fileyard.Downloads
import app.fileyard.Notifications
import app.fileyard.Prefs
import app.fileyard.net.ApiException
import app.fileyard.net.FileYardClient
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Saves a file, or a zip of several, into Downloads -- outside the app's own
 * lifetime.
 *
 * A download started from a screen dies with that screen's process, which on
 * Android is whenever the user switches to another app for long enough. So it
 * runs as a foreground worker with its own progress notification, the way
 * Google Drive and Dropbox do it, and WorkManager retries it when the network
 * comes back.
 *
 * Bytes land in a private staging file first, and are copied into Downloads
 * only once complete. Downloads would be one write fewer, but a pending
 * MediaStore row cannot be found again after the process dies, so it could
 * not be resumed, only abandoned. Staging also means a half-received file is
 * never visible to another app.
 *
 * The token is read from [Prefs], never passed in the input data: WorkManager
 * persists input data in its own database.
 */
class DownloadWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {

    private val name = inputData.getString(KEY_NAME) ?: "download"
    private val notificationId = FOREGROUND_ID_BASE + (id.hashCode() and 0x3fff)

    override suspend fun getForegroundInfo(): ForegroundInfo = foreground(0, -1)

    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val prefs = Prefs(applicationContext)
        if (!prefs.signedIn) return@withContext fail("Signed out")

        sweep(applicationContext)

        val spaceId = inputData.getString(KEY_SPACE) ?: return@withContext fail("Nothing to download")
        val zip = inputData.getBoolean(KEY_ZIP, false)
        val paths = if (zip) {
            pathsFile(applicationContext, id).takeIf { it.exists() }?.readLines()?.filter { it.isNotEmpty() }.orEmpty()
        } else {
            listOfNotNull(inputData.getString(KEY_PATH))
        }
        if (paths.isEmpty()) return@withContext fail("Nothing to download")
        val mimeType = inputData.getString(KEY_MIME).orEmpty()
        val snapshot = inputData.getString(KEY_SNAPSHOT).orEmpty()

        try {
            setForeground(foreground(0, -1))
        } catch (e: IllegalStateException) {
            // Android 12+ refuses a foreground start from the background, which
            // is where a retry after a network drop usually begins. The work
            // still runs, without a notification, inside the job's own window.
        }

        val part = partFile(applicationContext, id)
        part.parentFile?.mkdirs()
        val fetch = Fetch(FileYardClient(prefs.serverUrl, prefs.token))

        // Notifications are rate-limited by the system, and one update per
        // 64 KiB buffer would be hundreds a second on a fast LAN.
        var last = 0L
        val progress = Fetch.Progress { received, total ->
            val now = SystemClock.elapsedRealtime()
            if (now - last < UPDATE_MS) return@Progress
            last = now
            setProgressAsync(workDataOf(KEY_RECEIVED to received, KEY_TOTAL to total))
            setForegroundAsync(foreground(received, total))
        }

        try {
            if (zip) fetch.zip(spaceId, paths, part, { isStopped }, snapshot, progress)
            else fetch.file(spaceId, paths.single(), part, { isStopped }, snapshot, progress)
            // Stopped for a lost network or by the OS: keep the partial file
            // for the retry. A user cancel is cleaned up by [sweep].
            if (isStopped) return@withContext Result.retry()

            val saved = part.inputStream().use { Downloads.save(applicationContext, name, mimeType, it) }
            discard(part)
            pathsFile(applicationContext, id).delete()
            Notifications.notifyDownloaded(applicationContext, saved, mimeType)
            Result.success(workDataOf(KEY_NAME to saved.name))
        } catch (e: CancellationException) {
            throw e
        } catch (e: ApiException) {
            // A 4xx will be answered the same way next time: the file was
            // deleted or moved, or access was revoked. 408 and 429 are the
            // exceptions that do change with time.
            if (e.status in 400..499 && e.status != 408 && e.status != 429) {
                discard(part)
                fail(if (e.isNotFound) "No longer on the server" else e.message ?: "HTTP ${e.status}")
            } else retryOrFail(part, e)
        } catch (e: Exception) {
            retryOrFail(part, e)
        }
    }

    private fun retryOrFail(part: File, e: Exception): Result {
        // An error raised while stopping (a socket closed under the read) is
        // not the download failing; the result is ignored either way.
        if (isStopped) return Result.retry()
        if (runAttemptCount + 1 < MAX_ATTEMPTS) return Result.retry()
        discard(part)
        return fail(e.message ?: e.javaClass.simpleName)
    }

    private fun fail(reason: String): Result {
        Notifications.notifyDownloadFailed(applicationContext, name, reason)
        return Result.failure(workDataOf(KEY_NAME to name, KEY_ERROR to reason))
    }

    private fun foreground(received: Long, total: Long): ForegroundInfo {
        val ctx = applicationContext
        ctx.getSystemService(NotificationManager::class.java).createNotificationChannel(
            NotificationChannel(CHANNEL, "Downloads in progress", NotificationManager.IMPORTANCE_LOW)
        )
        val text = when {
            total > 0 -> "${Formatter.formatShortFileSize(ctx, received)} of ${Formatter.formatShortFileSize(ctx, total)}"
            received > 0 -> Formatter.formatShortFileSize(ctx, received)
            else -> "Waiting"
        }
        val builder = android.app.Notification.Builder(ctx, CHANNEL)
            .setContentTitle(name)
            .setContentText(text)
            .setSmallIcon(android.R.drawable.stat_sys_download)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .addAction(
                android.app.Notification.Action.Builder(
                    android.graphics.drawable.Icon.createWithResource(ctx, android.R.drawable.ic_menu_close_clear_cancel),
                    "Cancel",
                    WorkManager.getInstance(ctx).createCancelPendingIntent(id),
                ).build(),
            )
        if (total > 0) {
            // setProgress takes an Int; scale to per-mille so a file over 2 GiB does not overflow.
            builder.setProgress(1000, (received * 1000 / total).toInt(), false)
        } else {
            builder.setProgress(0, 0, true)
        }
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            ForegroundInfo(notificationId, builder.build(), ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            ForegroundInfo(notificationId, builder.build())
        }
    }

    companion object {
        const val TAG = "download"
        /** Carries the display name on the request, since WorkInfo does not expose input data. */
        const val NAME_TAG_PREFIX = "download-name:"
        const val KEY_RECEIVED = "received"
        const val KEY_TOTAL = "total"
        const val KEY_NAME = "name"
        const val KEY_ERROR = "error"
        private const val KEY_SPACE = "space"
        private const val KEY_PATH = "path"
        private const val KEY_MIME = "mime"
        private const val KEY_ZIP = "zip"
        /** A ZFS snapshot to read from; absent for the live space. */
        private const val KEY_SNAPSHOT = "snapshot"

        private const val CHANNEL = "downloads-progress"
        private const val FOREGROUND_ID_BASE = 20_000
        private const val UPDATE_MS = 500L
        private const val MAX_ATTEMPTS = 8

        fun file(context: Context, spaceId: String, path: String, name: String, mimeType: String, snapshot: String = "") {
            val request = request(
                name,
                workDataOf(
                    KEY_SPACE to spaceId, KEY_PATH to path, KEY_NAME to name, KEY_MIME to mimeType,
                    KEY_SNAPSHOT to snapshot,
                ),
            )
            WorkManager.getInstance(context).enqueue(request)
        }

        /**
         * The path list goes in a file beside the staging file, not in the
         * input data: WorkManager caps input data at 10 KB, which a selection
         * of a few hundred files passes.
         */
        fun zip(context: Context, spaceId: String, paths: List<String>, name: String, snapshot: String = "") {
            val request = request(
                name,
                workDataOf(
                    KEY_SPACE to spaceId, KEY_NAME to name, KEY_MIME to "application/zip", KEY_ZIP to true,
                    KEY_SNAPSHOT to snapshot,
                ),
            )
            pathsFile(context, request.id).apply { parentFile?.mkdirs() }.writeText(paths.joinToString("\n"))
            WorkManager.getInstance(context).enqueue(request)
        }

        private fun request(name: String, data: androidx.work.Data) =
                OneTimeWorkRequestBuilder<DownloadWorker>()
                    .setInputData(data)
                    .addTag(TAG)
                    .addTag(NAME_TAG_PREFIX + name)
                    // Expedited so it starts now rather than when the scheduler
                    // gets round to it; the user is watching for it.
                    .setExpedited(OutOfQuotaPolicy.RUN_AS_NON_EXPEDITED_WORK_REQUEST)
                    .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
                    .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 10, TimeUnit.SECONDS)
                    .build()

        fun cancel(context: Context, id: UUID) {
            WorkManager.getInstance(context).cancelWorkById(id)
        }

        /**
         * Deletes staging files that no unfinished download owns.
         *
         * A cancelled worker is stopped, not told why, so it cannot tell a
         * user's cancel (discard the bytes) from a lost network (keep them for
         * the retry). Sweeping by ownership afterwards needs no such guess.
         */
        fun sweep(context: Context) {
            val dir = stagingDir(context)
            val files = dir.listFiles() ?: return
            val live = WorkManager.getInstance(context).getWorkInfosByTag(TAG).get()
                .filterNot { it.state.isFinished }
                .map { it.id.toString() }
                .toSet()
            // The age check covers a request whose paths file is written just
            // before it is enqueued, and so is briefly owned by nothing.
            val settled = System.currentTimeMillis() - 60_000
            files.filter { it.name.substringBefore('.') !in live && it.lastModified() < settled }.forEach { it.delete() }
        }

        private fun stagingDir(context: Context) = File(context.noBackupFilesDir, "downloads")

        private fun partFile(context: Context, id: UUID) = File(stagingDir(context), "$id.part")

        private fun pathsFile(context: Context, id: UUID) = File(stagingDir(context), "$id.paths")

        private fun discard(part: File) {
            part.delete()
            Fetch.etagFileOf(part).delete()
        }

        /** The display name a request was enqueued with. */
        fun nameOf(info: WorkInfo): String =
            info.tags.firstOrNull { it.startsWith(NAME_TAG_PREFIX) }?.removePrefix(NAME_TAG_PREFIX) ?: "download"
    }
}
