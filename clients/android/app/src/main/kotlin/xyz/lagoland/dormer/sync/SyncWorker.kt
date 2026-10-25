package xyz.lagoland.dormer.sync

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
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import xyz.lagoland.dormer.Prefs
import xyz.lagoland.dormer.net.ApiException
import xyz.lagoland.dormer.net.DormerClient
import java.util.concurrent.TimeUnit

class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val prefs = Prefs(applicationContext)
        if (!prefs.signedIn) return@withContext Result.success()
        val store = SyncStore(applicationContext)
        try {
            setForeground(notification("Preparing folder sync", 0, 0))
            val requestedMount = inputData.getLong("mount_id", 0)
            val mounts = store.mounts().filter { it.enabled && (requestedMount == 0L || it.id == requestedMount) }
            val outcome = runMountBatch(
                mounts = mounts,
                run = { mount ->
                    store.start(mount.id)
                    var done = 0
                    SyncRunner(applicationContext, DormerClient(prefs.serverUrl, prefs.token), store, { isStopped }) { path ->
                        store.progress(mount.id, path, ++done)
                    }.run(mount)
                },
                onStart = { mount, index, total ->
                    setForegroundAsync(notification("Syncing ${mount.name}", index, total))
                },
                onFailure = { mount, error ->
                    store.fail(mount.id, failureText(error))
                    when {
                        error is ApiException && error.isUnauthorized -> MountFailureAction.STOP
                        error is ApiException && error.isForbidden -> MountFailureAction.CONTINUE
                        error is SecurityException -> MountFailureAction.CONTINUE
                        error.message?.contains("no space", ignoreCase = true) == true -> MountFailureAction.CONTINUE
                        error.message?.contains("selected folder is no longer available", ignoreCase = true) == true -> MountFailureAction.CONTINUE
                        else -> MountFailureAction.RETRY
                    }
                },
            )
            when {
                outcome.stopped -> Result.failure()
                outcome.retry -> Result.retry()
                else -> Result.success()
            }
        } finally { store.close() }
    }

    private fun failureText(error: Exception): String = when (error) {
        is SecurityException -> "Paused: folder permission was revoked; select the folder again"
        is ApiException -> when {
            error.isUnauthorized -> "Paused: sign in again"
            error.isForbidden -> "Paused: access to this server folder was removed"
            else -> "Failed: server returned ${error.status}; will retry"
        }
        else -> when {
            error.message?.contains("no space", ignoreCase = true) == true ->
                "Paused: this device does not have enough free storage"
            error.message?.contains("selected folder is no longer available", ignoreCase = true) == true ->
                "Paused: selected folder is unavailable; reconnect it before syncing"
            else -> "Failed: ${error.message ?: error.javaClass.simpleName}; will retry"
        }
    }

    private fun notification(title: String, progress: Int, total: Int): ForegroundInfo {
        applicationContext.getSystemService(NotificationManager::class.java).createNotificationChannel(
            NotificationChannel(CHANNEL, "Folder sync", NotificationManager.IMPORTANCE_LOW)
        )
        val builder = android.app.Notification.Builder(applicationContext, CHANNEL)
            .setContentTitle(title)
            .setContentText(if (total > 0) "${progress + 1} of $total folders" else "Checking configured folders")
            .setSmallIcon(android.R.drawable.stat_notify_sync)
            .setOngoing(true)
            .addAction(
                android.app.Notification.Action.Builder(
                    android.graphics.drawable.Icon.createWithResource(
                        applicationContext,
                        android.R.drawable.ic_menu_close_clear_cancel,
                    ),
                    "Cancel",
                    WorkManager.getInstance(applicationContext).createCancelPendingIntent(id),
                ).build(),
            )
        if (total > 0) builder.setProgress(total, progress, false)
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            ForegroundInfo(NOTIFICATION_ID, builder.build(), ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            ForegroundInfo(NOTIFICATION_ID, builder.build())
        }
    }

    companion object {
        private const val PERIODIC = "folder-sync-periodic"
        private const val NOW = "folder-sync-now"
        private const val CHANNEL = "folder-sync"
        private const val NOTIFICATION_ID = 2
        private val constraints = Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()

        fun schedule(context: Context) {
            WorkManager.getInstance(context).enqueueUniquePeriodicWork(
                PERIODIC, ExistingPeriodicWorkPolicy.UPDATE,
                PeriodicWorkRequestBuilder<SyncWorker>(15, TimeUnit.MINUTES).setConstraints(constraints).build(),
            )
        }
        fun runNow(context: Context) {
            runNow(context, null)
        }

        fun runNow(context: Context, mountId: Long?) {
            WorkManager.getInstance(context).enqueueUniqueWork(
                if (mountId == null) NOW else "$NOW-$mountId", ExistingWorkPolicy.KEEP,
                OneTimeWorkRequestBuilder<SyncWorker>().setConstraints(constraints).apply {
                    if (mountId != null) setInputData(androidx.work.workDataOf("mount_id" to mountId))
                }.build(),
            )
        }
    }
}
