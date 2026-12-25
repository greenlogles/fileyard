package app.fileyard.net

import java.io.IOException
import org.json.JSONObject

/**
 * The wire types, and nothing else.
 *
 * This file and [FileYardClient] import nothing from `android.*` on purpose: the
 * protocol is the part most worth testing, and keeping it off the platform lets
 * it run under plain JUnit against a real server instead of an emulator.
 */

data class Space(
    val id: String,
    val name: String,
    val slug: String,
    val backend: String,
    val isPersonal: Boolean,
    val role: String,
    /**
     * The server shows this space's ZFS snapshots (an attach entry with
     * snapshots=1). Whether they can actually be read is answered when they
     * are listed, not here.
     */
    val snapshots: Boolean = false,
) {
    companion object {
        fun from(o: JSONObject) = Space(
            id = o.getString("id"),
            name = o.optString("name"),
            slug = o.optString("slug"),
            backend = o.optString("backend", "local"),
            isPersonal = o.optBoolean("isPersonal"),
            role = o.optString("role"),
            snapshots = o.optBoolean("snapshots"),
        )
    }
}

/** One ZFS snapshot of a space's dataset. Read-only; the server never creates or deletes one. */
data class Snapshot(
    val name: String,
    /** ISO-8601, when the snapshot was taken. */
    val createdAt: String,
) {
    companion object {
        fun from(o: JSONObject) = Snapshot(
            name = o.optString("name"),
            createdAt = o.optString("createdAt"),
        )
    }
}

data class Entry(
    val path: String,
    val name: String,
    val size: Long,
    val modTime: String,
    val isDir: Boolean,
    val etag: String,
    val mimeType: String,
    /** How the file is previewed; empty when there is no preview. */
    val preview: String,
    /**
     * Whether the server can produce a thumbnail.
     *
     * Read from the server rather than inferred from [preview] or from a list
     * of extensions here. This app originally asked only for `preview ==
     * "image"`, which was wrong the moment the server learned HEIC and camera
     * RAW: those are exactly the formats a phone produces, and the app would
     * have shown a file-extension tile for every one of them.
     */
    val thumb: Boolean,
) {
    val hasThumbnail: Boolean get() = thumb

    companion object {
        fun from(o: JSONObject) = Entry(
            path = o.optString("path"),
            name = o.optString("name"),
            size = o.optLong("size"),
            modTime = o.optString("modTime"),
            isDir = o.optBoolean("isDir"),
            etag = o.optString("etag"),
            mimeType = o.optString("mimeType"),
            preview = o.optString("preview"),
            thumb = o.optBoolean("thumb"),
        )
    }
}

data class Page(
    val entries: List<Entry>,
    val total: Int,
    /** Empty on the last page. */
    val nextCursor: String,
)

data class StorageSummary(
    val quotaBytes: Long,
    val usageBytes: Long,
    val liveBytes: Long,
    val trashBytes: Long,
    val versionBytes: Long,
    val freeBytes: Long,
    val totalBytes: Long,
) {
    companion object {
        fun from(o: JSONObject) = StorageSummary(
            quotaBytes = o.optLong("quotaBytes"),
            usageBytes = o.optLong("usageBytes"),
            liveBytes = o.optLong("liveBytes"),
            trashBytes = o.optLong("trashBytes"),
            versionBytes = o.optLong("versionBytes"),
            freeBytes = o.optLong("freeBytes"),
            totalBytes = o.optLong("totalBytes"),
        )
    }
}

data class Change(
    val seq: Long,
    val fileId: String,
    val path: String,
    val kind: String,
    val oldPath: String,
    val isDir: Boolean,
    val size: Long,
    val modTime: String,
    val etag: String,
) {
    companion object {
        fun from(o: JSONObject) = Change(
            seq = o.optLong("seq"), fileId = o.optString("fileId"),
            path = o.optString("path"), kind = o.optString("kind"),
            oldPath = o.optString("oldPath"), isDir = o.optBoolean("isDir"),
            size = o.optLong("size"), modTime = o.optString("modTime"),
            etag = o.optString("etag"),
        )
    }
}

data class ChangeFeed(
    val changes: List<Change>,
    val cursor: Long,
    val more: Boolean,
    val resyncRequired: Boolean,
) {
    companion object {
        fun from(o: JSONObject): ChangeFeed {
            val a = o.optJSONArray("changes")
            return ChangeFeed(
                changes = if (a == null) emptyList() else (0 until a.length()).map { Change.from(a.getJSONObject(it)) },
                cursor = o.optLong("cursor"), more = o.optBoolean("more"),
                resyncRequired = o.optBoolean("resyncRequired"),
            )
        }
    }
}

/** An upload session in progress. */
data class Upload(
    val id: String,
    val path: String,
    val size: Long,
    /**
     * The offset the server actually holds. The only value to resume from --
     * what this client believes it sent is a guess, and a wrong guess writes
     * the file's bytes at the wrong place rather than failing.
     */
    val received: Long,
) {
    companion object {
        fun from(o: JSONObject) = Upload(
            id = o.optString("id"),
            path = o.optString("path"),
            size = o.optLong("size"),
            received = o.optLong("received"),
        )
    }
}

/** What a sign-in produced. */
sealed interface SignIn {
    /** Signed in. The client now holds a session and can mint an app token. */
    data class Complete(val username: String) : SignIn

    /**
     * A second factor is needed. No cookie was set, so nothing is signed in
     * until [FileYardClient.verifyTwoFactor] is called with this challenge.
     */
    data class TwoFactorRequired(val challenge: String) : SignIn
}

/** The request got no answer, as opposed to a failure to read the file being sent. */
class ConnectionException(cause: IOException) : IOException(cause.message, cause)

/**
 * A response the server refused.
 *
 * Carries the status because the text is explicitly not a contract -- the API
 * says so -- and every decision this client makes is on the code.
 */
class ApiException(val status: Int, val detail: String, val response: JSONObject? = null) :
    RuntimeException(if (detail.isEmpty()) "HTTP $status" else detail) {

    val isUnauthorized: Boolean get() = status == 401
    val isForbidden: Boolean get() = status == 403
    val isNotFound: Boolean get() = status == 404
    val isConflict: Boolean get() = status == 409
    val isPreconditionFailed: Boolean get() = status == 412
    val isUnsupportedMedia: Boolean get() = status == 415
}
