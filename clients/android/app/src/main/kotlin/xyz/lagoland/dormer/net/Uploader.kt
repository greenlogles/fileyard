package xyz.lagoland.dormer.net

import java.io.IOException
import java.io.InputStream

/**
 * Sends one file to a space, resumably.
 *
 * # Every upload is resumable, including the small ones
 *
 * A single PUT would be one request instead of three, and for a 3 MB photo on
 * a LAN that is the faster thing to do. It is not the thing done here: a phone
 * uploading a camera roll is interrupted constantly -- the screen locks, the
 * network switches from wifi to mobile, the OS stops the job -- and a second
 * code path exists exactly for the case that is least likely to survive. One
 * path that always resumes is worth more than a fast path that sometimes has
 * to start a 400 MB video again.
 *
 * # The offset comes from the server, never from here
 *
 * [Upload.received] is the only value a chunk is sent at. What this client
 * believes it sent is a guess, and after a killed process or a retried request
 * it is a wrong one -- and a wrong offset does not fail, it writes the bytes in
 * the wrong place and publishes a corrupt file that looks fine in a listing.
 */
class Uploader(
    private val client: DormerClient,
    private val chunkSize: Int = DEFAULT_CHUNK,
) {

    /**
     * Uploads [size] bytes to [path] within [spaceId] and returns the published
     * entry.
     *
     * [resumeId] is a session from an earlier attempt, if one was persisted.
     * [onSession] is called with the session id *before* any bytes are sent, so
     * a caller that wants to resume across process death has somewhere to write
     * it down while it is still worth having.
     *
     * [open] must return a fresh stream positioned at the start of the file; it
     * is called once per attempt, and the uploader skips to the server's offset
     * itself.
     */
    fun upload(
        spaceId: String,
        path: String,
        size: Long,
        resumeId: String? = null,
        onSession: (String) -> Unit = {},
        onProgress: (sent: Long, total: Long) -> Unit = { _, _ -> },
        open: () -> InputStream,
    ): Entry {
        var session = resumeId?.let { existing ->
            // The server prunes abandoned sessions, and a phone can be offline
            // for a week. A stale id is an ordinary outcome, not a failure.
            try {
                val u = client.uploadStatus(existing)
                if (u.size == size && u.path.endsWith(path.substringAfterLast('/'))) u else null
            } catch (e: ApiException) {
                if (e.isNotFound) null else throw e
            }
        }

        if (session == null) {
            session = client.beginUpload(spaceId, path, size)
            onSession(session.id)
        }

        var offset = session.received
        onProgress(offset, size)

        if (offset < size) {
            open().use { input ->
                skipFully(input, offset)
                val buf = ByteArray(chunkSize)
                while (offset < size) {
                    val want = minOf(chunkSize.toLong(), size - offset).toInt()
                    val n = readFully(input, buf, want)
                    if (n == 0) {
                        // The file shrank underneath us -- the user deleted or
                        // replaced it mid-upload. Publishing what we have would
                        // store a truncated file under a name that claims to be
                        // the original.
                        client.abortUpload(session.id)
                        throw IOException("$path ended at $offset of $size bytes")
                    }
                    val after = client.uploadChunk(session.id, offset, buf, n)
                    if (after.received == offset) {
                        throw IOException("the server accepted no bytes at offset $offset")
                    }
                    if (after.received < offset) {
                        // The server holds less than we thought: an earlier
                        // chunk was rolled back. Re-open and start from its
                        // offset rather than carrying on from a fiction.
                        offset = after.received
                        onProgress(offset, size)
                        return upload(spaceId, path, size, session.id, onSession, onProgress, open)
                    }
                    offset = after.received
                    onProgress(offset, size)
                }
            }
        }

        return client.completeUpload(session.id)
    }

    private fun skipFully(input: InputStream, count: Long) {
        var left = count
        while (left > 0) {
            val n = input.skip(left)
            if (n <= 0) {
                // skip is allowed to return 0 for reasons of its own, so fall
                // back to reading rather than spinning.
                if (input.read() < 0) throw IOException("cannot resume: the file is shorter than $count bytes")
                left--
            } else {
                left -= n
            }
        }
    }

    private fun readFully(input: InputStream, buf: ByteArray, want: Int): Int {
        var got = 0
        while (got < want) {
            val n = input.read(buf, got, want - got)
            if (n < 0) break
            got += n
        }
        return got
    }

    companion object {
        /**
         * 4 MB. Small enough that a dropped connection costs little and that a
         * reverse proxy's default request-size cap is nowhere near, large
         * enough that a 4 GB video is not 40,000 requests.
         */
        const val DEFAULT_CHUNK = 4 * 1024 * 1024
    }
}
