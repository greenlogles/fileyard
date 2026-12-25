package app.fileyard.backup

import android.content.Context
import android.provider.MediaStore
import android.util.Log
import app.fileyard.Prefs
import app.fileyard.net.ApiException
import app.fileyard.net.ConnectionException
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
    /** File [done] of the [total] being rearranged on the server, before anything is sent. */
    data class Moving(val done: Int, val total: Int)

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
        val rearranged: Rearranger.Outcome? = null,
        /** Left out because they failed too often. */
        val givenUp: Int = 0,
        /** Why the run ended early, when a later one may do better. */
        val interrupted: String? = null,
        /** Set when the run stopped for a reason no retry will fix. */
        val fatal: String? = null,
    )

    private val scanner = MediaScanner(context)
    private val queue = BackupQueue(context)
    private val uploader = Uploader(client)
    private val resolver = context.contentResolver

    suspend fun run(
        onMoving: (Moving) -> Unit,
        onProgress: (Progress) -> Unit,
        stopped: () -> Boolean,
        retryGivenUp: Boolean = false,
    ): Outcome {
        val spaceId = prefs.backupSpaceId
        if (spaceId.isEmpty()) return Outcome(0, 0, 0, 0, fatal = "no space chosen")

        val remote = RemoteFolders(client, spaceId)
        val rearranged = try {
            if (prefs.rearrangeBackup) rearrange(spaceId, remote, onMoving, stopped) else null
        } catch (e: ApiException) {
            if (!e.isUnauthorized) throw e
            return Outcome(0, 0, 0, 0, fatal = TOKEN_REJECTED)
        }

        val all = scanner.scan(prefs.includeVideo, prefs.backupFolders)
        val (backedUp, rest) = all.partition { queue.isUploaded(it.id, it.size) }
        if (retryGivenUp) queue.forgetFailures()
        val pending = rest.filter { queue.failures(it.id) < BackupQueue.MAX_ATTEMPTS }

        var uploaded = 0
        var settled = 0
        var failed = 0
        val skipped = all.size - pending.size
        var givenUp = rest.size - pending.size
        var interrupted: String? = null
        val failures = Failures { spaceAnswers(spaceId) }

        for ((index, item) in pending.withIndex()) {
            if (stopped()) break
            val coverage = BackupCoverage(backedUp.size + uploaded + settled, all.size)
            onProgress(Progress(index, pending.size, item.name, coverage))

            try {
                val sent = send(spaceId, remote, item)
                queue.markUploaded(item.id, item.size, sent.path)
                if (sent.transferred) uploaded++ else settled++
                failures.succeeded()
            } catch (e: Exception) {
                if (e !is ApiException && e !is IOException) throw e
                if (e is ApiException && e.isUnauthorized) {
                    // The token was revoked or expired. Retrying is pointless
                    // and hammers the server while the user is told nothing.
                    return Outcome(
                        uploaded, settled, skipped, failed, rearranged,
                        fatal = TOKEN_REJECTED,
                    )
                }
                Log.w(TAG, "upload ${item.name} failed", e)
                failed++
                when (failures.judge(e)) {
                    Failures.Verdict.COUNT -> {
                        queue.recordFailure(item.id, e.message.orEmpty())
                        if (queue.failures(item.id) >= BackupQueue.MAX_ATTEMPTS) givenUp++
                    }
                    Failures.Verdict.TRY_LATER -> Unit
                    Failures.Verdict.STOP -> {
                        interrupted = if (e is ConnectionException) "the server could not be reached" else e.message
                        break
                    }
                }
            }
        }

        return Outcome(uploaded, settled, skipped, failed, rearranged, givenUp, interrupted)
    }

    private fun spaceAnswers(spaceId: String): Boolean = try {
        client.list(spaceId, "", limit = 1)
        true
    } catch (_: ApiException) {
        false
    } catch (_: IOException) {
        false
    }

    private fun rearrange(
        spaceId: String,
        remote: RemoteFolders,
        onMoving: (Moving) -> Unit,
        stopped: () -> Boolean,
    ): Rearranger.Outcome {
        val files = misplacedBackups(prefs, scanner, queue)
        val outcome = Rearranger(client, spaceId, remote, queue::setPath)
            .run(files, { onMoving(Moving(it, files.size)) }, stopped)
        // An interrupted one carries on in the next run.
        if (outcome.finished) prefs.rearrangeBackup = false
        return outcome
    }

    /** Where an item ended up, and whether its bytes had to be sent. */
    private data class Sent(val path: String, val transferred: Boolean)

    private fun send(spaceId: String, remote: RemoteFolders, item: MediaItem): Sent {
        val layout = prefs.backupLayout
        val name = Naming.sanitize(item.name)

        // Already there at the same size, in this layout or an earlier one. This
        // is a reinstall, or a queue that was cleared: settle it rather than
        // sending the bytes again.
        for (candidate in listOf(layout) + (BackupLayout.ALL - layout)) {
            val folder = candidate.folder(prefs.backupFolder, item)
            val contents = remote.contents(folder)
            val same = Naming.uniqueName(name, item.size, contents)
            if (contents[same] == item.size) return Sent("$folder/$same", transferred = false)
        }

        val folder = layout.folder(prefs.backupFolder, item)
        remote.create(folder)
        val contents = remote.contents(folder)
        val free = Naming.uniqueName(name, item.size, contents)
        val path = "$folder/$free"
        if (contents[free] == item.size) return Sent(path, transferred = false)

        uploader.upload(
            spaceId = spaceId,
            path = path,
            size = item.size,
            resumeId = queue.session(item.id),
            onSession = { queue.setSession(item.id, it) },
            open = { openOriginal(item) },
        )
        contents[free] = item.size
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
        const val TOKEN_REJECTED = "the server rejected this device's token"
    }
}

/** What moving to the current layout would move. Includes folders and videos no longer chosen for backup. */
fun misplacedBackups(prefs: Prefs, scanner: MediaScanner, queue: BackupQueue): List<Misplaced> {
    val layout = prefs.backupLayout
    val root = prefs.backupFolder
    val items = scanner.scan(includeVideo = true).map {
        Placement(it.id, it.size, layout.folder(root, it), Naming.sanitize(it.name))
    }
    return misplaced(items, queue.recorded())
}
