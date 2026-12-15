package app.fileyard.download

import app.fileyard.net.ApiException
import app.fileyard.net.FileYardClient
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.io.InputStream

/**
 * Fetches server bytes into a private staging file, resuming where an earlier
 * attempt stopped.
 *
 * Pure JVM on purpose: the resume rules are the part worth testing, and they
 * run against a real server in [app.fileyard.ProtocolTest] with no Android
 * runtime.
 *
 * The ETag a partial file was started from is kept beside it (`<part>.etag`).
 * Without it there is nothing to put in If-Range, and resuming without If-Range
 * is how a file edited between two attempts ends up as the old version's head
 * glued to the new version's tail -- a corrupt file that saves without error.
 */
class Fetch(private val client: FileYardClient) {

    /** Called with bytes received so far and the total, or -1 when the server did not say. */
    fun interface Progress {
        fun update(received: Long, total: Long)
    }

    /**
     * Downloads one file into [part], continuing an earlier partial download of
     * it if the server allows. A non-empty [snapshot] reads the file as it was
     * in that ZFS snapshot.
     */
    fun file(spaceId: String, path: String, part: File, stopped: () -> Boolean, snapshot: String = "", progress: Progress) {
        val etagFile = etagFileOf(part)
        val etag = etagFile.takeIf { it.exists() }?.readText()?.ifEmpty { null }
        val offset = if (etag != null && part.exists()) part.length() else 0L

        val response = try {
            if (snapshot.isEmpty()) client.openFrom(spaceId, path, offset, etag)
            else client.openSnapshotFrom(spaceId, snapshot, path, offset, etag)
        } catch (e: ApiException) {
            // 416: the partial is already as long as the file -- an attempt
            // received every byte and was stopped before saving. Rare enough
            // that starting over beats deciding whether those bytes are sound;
            // offset 0 is never refused, so this recurses at most once.
            if (e.status != 416 || offset == 0L) throw e
            part.delete()
            etagFile.delete()
            return file(spaceId, path, part, stopped, snapshot, progress)
        }
        response.use { res ->
            val body = res.body ?: throw IOException("empty response body")
            val start: Long
            val total: Long
            if (res.code == 206) {
                // Checked rather than trusted: appending a range that starts
                // anywhere else silently corrupts the file.
                val range = res.header("Content-Range").orEmpty()
                val m = CONTENT_RANGE.matchEntire(range)
                    ?: throw IOException("unexpected Content-Range \"$range\"")
                if (m.groupValues[1].toLong() != offset) throw IOException("server resumed at the wrong offset: $range")
                start = offset
                total = m.groupValues[2].toLongOrNull() ?: -1L
            } else {
                start = 0L
                total = body.contentLength()
                // Written before the first byte, so an interruption from here
                // on resumes against the version these bytes came from.
                val fresh = res.header("ETag").orEmpty()
                if (fresh.isEmpty()) etagFile.delete() else etagFile.writeText(fresh)
            }
            copy(body.byteStream(), part, append = start > 0, start, total, stopped, progress)
            if (!stopped() && total >= 0 && part.length() != total) {
                throw IOException("download ended early: ${part.length()} of $total bytes")
            }
        }
    }

    /**
     * Streams a zip of [paths] into [part]. Always from the start: the archive
     * is built as it is sent, so there is no stable byte offset to resume from.
     */
    fun zip(spaceId: String, paths: List<String>, part: File, stopped: () -> Boolean, snapshot: String = "", progress: Progress) {
        etagFileOf(part).delete()
        val response = if (snapshot.isEmpty()) client.zip(spaceId, paths) else client.snapshotZip(spaceId, snapshot, paths)
        response.use { body ->
            copy(body.byteStream(), part, append = false, 0L, body.contentLength(), stopped, progress)
        }
    }

    private fun copy(
        input: InputStream,
        part: File,
        append: Boolean,
        start: Long,
        total: Long,
        stopped: () -> Boolean,
        progress: Progress,
    ) {
        var received = start
        progress.update(received, total)
        FileOutputStream(part, append).use { out ->
            val buf = ByteArray(BUFFER)
            while (!stopped()) {
                val n = input.read(buf)
                if (n < 0) break
                out.write(buf, 0, n)
                received += n
                progress.update(received, total)
            }
            // A resumed attempt relies on part.length() being bytes that
            // really reached the disk.
            out.fd.sync()
        }
    }

    companion object {
        private const val BUFFER = 64 * 1024
        private val CONTENT_RANGE = Regex("""bytes (\d+)-\d+/(\d+|\*)""")

        fun etagFileOf(part: File) = File(part.path + ".etag")
    }
}
