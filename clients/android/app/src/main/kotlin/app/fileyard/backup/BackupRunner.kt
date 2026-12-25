package app.fileyard.backup

import android.content.Context
import android.provider.MediaStore
import android.util.Log
import app.fileyard.Prefs
import app.fileyard.net.ApiException
import app.fileyard.net.FileYardClient
import app.fileyard.net.Uploader
import java.io.IOException
import java.io.InputStream

/**
 * One pass over the camera roll.
 *
 * Ordered oldest-first and interruptible at every item: the OS will stop this
 * mid-run whenever it likes, and the only design that survives that is one
 * where stopping costs at most the chunk in flight. Nothing is marked uploaded
 * before the server has published it.
 */
class BackupRunner(
    private val context: Context,
    private val prefs: Prefs,
    private val client: FileYardClient,
) {
    /** [done] of the [total] items this run has to send; [coverage] counts everything on the phone. */
    data class Progress(val done: Int, val total: Int, val name: String, val coverage: BackupCoverage)

    data class Outcome(
        /** Items whose bytes were actually sent. */
        val uploaded: Int,
        /**
         * Items already on the server, found by name and size and recorded
         * without transferring anything.
         *
         * Counted apart from [uploaded] because reporting them together is a
         * lie the user cannot check: after a reinstall the queue is empty and
         * every file settles, and "backed up 4,000 items" over a connection
         * that carried nothing is exactly the kind of confident wrong number
         * that stops a person trusting the rest of the screen.
         */
        val settled: Int,
        val skipped: Int,
        val failed: Int,
        /** Set when the run stopped for a reason no retry will fix. */
        val fatal: String? = null,
    )

    private val scanner = MediaScanner(context)
    private val queue = BackupQueue(context)
    private val uploader = Uploader(client)
    private val resolver = context.contentResolver

    private val createdFolders = mutableSetOf<String>()
    private val folderContents = mutableMapOf<String, MutableMap<String, Long>>()

    suspend fun run(
        onProgress: (Progress) -> Unit,
        stopped: () -> Boolean,
    ): Outcome {
        val spaceId = prefs.backupSpaceId
        if (spaceId.isEmpty()) return Outcome(0, 0, 0, 0, fatal = "no space chosen")

        val all = scanner.scan(prefs.includeVideo, prefs.backupFolders)
        val (backedUp, rest) = all.partition { queue.isUploaded(it.id, it.size) }
        val pending = rest.filter { queue.failures(it.id) < BackupQueue.MAX_ATTEMPTS }

        var uploaded = 0
        var settled = 0
        var failed = 0
        val skipped = all.size - pending.size

        for ((index, item) in pending.withIndex()) {
            if (stopped()) break
            val coverage = BackupCoverage(backedUp.size + uploaded + settled, all.size)
            onProgress(Progress(index, pending.size, item.name, coverage))

            try {
                val sent = send(spaceId, item)
                queue.markUploaded(item.id, item.size, sent.path)
                if (sent.transferred) uploaded++ else settled++
            } catch (e: ApiException) {
                if (e.isUnauthorized) {
                    // The token was revoked or expired. Retrying is pointless
                    // and hammers the server while the user is told nothing.
                    return Outcome(
                        uploaded, settled, skipped, failed,
                        fatal = "the server rejected this device's token",
                    )
                }
                failed++
                queue.recordFailure(item.id, e.message.orEmpty())
                Log.w(TAG, "upload ${item.name} failed", e)
            } catch (e: IOException) {
                failed++
                queue.recordFailure(item.id, e.message.orEmpty())
                Log.w(TAG, "upload ${item.name} failed", e)
            }
        }

        return Outcome(uploaded, settled, skipped, failed)
    }

    /** Where an item ended up, and whether its bytes had to be sent. */
    private data class Sent(val path: String, val transferred: Boolean)

    private fun send(spaceId: String, item: MediaItem): Sent {
        val desired = Naming.remotePath(prefs.backupFolder, item.takenAt, item.name)
        val folder = Naming.folderOf(desired)

        if (createdFolders.add(folder)) {
            client.createFolder(spaceId, folder)
        }
        val contents = folderContents.getOrPut(folder) {
            client.listAll(spaceId, folder).associate { it.name to it.size }.toMutableMap()
        }

        val name = Naming.uniqueName(desired.substringAfterLast('/'), item.size, contents)
        val path = "$folder/$name"

        // Already there at the same size. This is a reinstall, or a queue that
        // was cleared: settle it rather than sending the bytes again.
        if (contents[name] == item.size) {
            return Sent(path, transferred = false)
        }

        uploader.upload(
            spaceId = spaceId,
            path = path,
            size = item.size,
            resumeId = queue.session(item.id),
            onSession = { queue.setSession(item.id, it) },
            open = { openOriginal(item) },
        )
        contents[name] = item.size
        return Sent(path, transferred = true)
    }

    /**
     * Opens the file with its location metadata intact.
     *
     * Without ACCESS_MEDIA_LOCATION honoured here the system hands over a copy
     * with the GPS tags removed, and the backup quietly becomes a worse copy
     * than the original -- discovered years later, when the photo map is empty.
     */
    private fun openOriginal(item: MediaItem): InputStream {
        val original = MediaStore.setRequireOriginal(item.uri)
        return try {
            resolver.openInputStream(original)
        } catch (e: SecurityException) {
            // The permission was not granted, or this provider will not give up
            // the original. A photo without its coordinates beats no photo.
            Log.i(TAG, "no original for ${item.name}: ${e.message}")
            resolver.openInputStream(item.uri)
        } catch (e: UnsupportedOperationException) {
            resolver.openInputStream(item.uri)
        } ?: throw IOException("cannot read ${item.name}")
    }

    fun close() = queue.close()

    private companion object {
        const val TAG = "FileYardBackup"
    }
}
