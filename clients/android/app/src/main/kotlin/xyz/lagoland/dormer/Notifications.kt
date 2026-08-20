package xyz.lagoland.dormer

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat

/**
 * The "file downloaded" notification.
 *
 * Tapping it opens the saved file with `ACTION_VIEW` on the `content://` URI
 * [Downloads] already produced -- the same handoff Dropbox and Google Drive use,
 * so a PDF opens in whatever PDF viewer is installed rather than inside this app.
 */
object Notifications {
    private const val CHANNEL = "downloads"
    private const val CONFLICT_CHANNEL = "sync-conflicts"
    private var nextId = DOWNLOAD_ID_BASE

    fun notifyDownloaded(context: Context, saved: SavedDownload, mimeType: String) {
        val manager = NotificationManagerCompat.from(context)
        // Runtime permission on API 33+; a refusal here just means no notification,
        // the file is already saved either way.
        if (!manager.areNotificationsEnabled()) return

        val nm = context.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL, "Downloads", NotificationManager.IMPORTANCE_DEFAULT)
        )

        val viewIntent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(saved.uri, mimeType.ifEmpty { "*/*" })
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        val pending = PendingIntent.getActivity(
            context,
            0,
            viewIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )

        val notification = NotificationCompat.Builder(context, CHANNEL)
            .setContentTitle(saved.name)
            .setContentText("Downloaded")
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentIntent(pending)
            .setAutoCancel(true)
            .build()

        // A fresh id per download rather than one reused id, so downloading a
        // second file does not silently replace the first file's notification
        // before the user has tapped it.
        manager.notify(nextId++, notification)
    }

    fun notifySyncConflict(context: Context, conflictId: Long, mountName: String, path: String) {
        val manager = NotificationManagerCompat.from(context)
        if (!manager.areNotificationsEnabled()) return
        context.getSystemService(NotificationManager::class.java).createNotificationChannel(
            NotificationChannel(CONFLICT_CHANNEL, "Sync conflicts", NotificationManager.IMPORTANCE_HIGH)
        )
        val review = Intent(context, xyz.lagoland.dormer.ui.MainActivity::class.java)
            .putExtra("sync_conflict", conflictId)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP)
        val pending = PendingIntent.getActivity(
            context, conflictId.toInt(), review,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        manager.notify(
            (CONFLICT_ID_BASE + conflictId).toInt(),
            NotificationCompat.Builder(context, CONFLICT_CHANNEL)
                .setContentTitle("Sync conflict in $mountName")
                .setContentText(path)
                .setStyle(NotificationCompat.BigTextStyle().bigText("Both copies were preserved. Review $path in Dormer."))
                .setSmallIcon(android.R.drawable.stat_notify_error)
                .setContentIntent(pending)
                .setAutoCancel(true)
                .build(),
        )
    }

    fun dismissSyncConflict(context: Context, conflictId: Long) {
        NotificationManagerCompat.from(context).cancel((CONFLICT_ID_BASE + conflictId).toInt())
    }

    private const val DOWNLOAD_ID_BASE = 1000
    private const val CONFLICT_ID_BASE = 100_000L
}
