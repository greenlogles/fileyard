package app.fileyard.net

import okhttp3.Cookie
import okhttp3.CookieJar
import okhttp3.FormBody
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import okio.BufferedSink
import okio.source
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.TimeUnit

/**
 * The FileYard HTTP API, as this app uses it.
 *
 * Calls block. They are made from a coroutine on an IO dispatcher or from a
 * WorkManager worker, both of which already have a thread to spend, and a
 * blocking call is far easier to reason about when the interesting cases are
 * "resume this upload from the offset the server reports".
 *
 * # Two credentials, and why the app ends up holding the weaker one
 *
 * Signing in through the browser yields an app token directly; see
 * [BrowserSignIn]. Signing in with a password in the app yields a session cookie, which can do anything the
 * user can -- including minting tokens and disabling 2FA. An app token cannot:
 * the server refuses it on the account-management endpoints. So the sign-in
 * screen uses the password once, immediately trades it for an app token, and
 * drops the session. A phone that is lost then hands over a credential that can
 * be revoked from the web UI and that cannot lock the user out of their own
 * account.
 */
class FileYardClient(
    baseUrl: String,
    /** An app token, when one has already been obtained. */
    @Volatile var token: String? = null,
    http: OkHttpClient? = null,
) {
    val base: HttpUrl = normalize(baseUrl)

    private val jar = MemoryCookieJar()

    @Volatile
    private var csrf: String? = null

    private val http: OkHttpClient = (http ?: OkHttpClient())
        .newBuilder()
        .cookieJar(jar)
        // Generous, and deliberately not uniform: a phone on a weak signal
        // needs a long read timeout, but a call timeout would kill a large
        // upload that is progressing perfectly well.
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(60, TimeUnit.SECONDS)
        .writeTimeout(120, TimeUnit.SECONDS)
        .retryOnConnectionFailure(true)
        .build()

    // ---- auth ----------------------------------------------------------

    fun signIn(email: String, password: String): SignIn {
        val body = JSONObject().put("email", email).put("password", password)
        val o = postJson(base.newBuilder().addPathSegments("api/auth/login").build(), body)
        return session(o)
    }

    fun verifyTwoFactor(challenge: String, code: String): SignIn {
        val body = JSONObject().put("challenge", challenge).put("code", code)
        val o = postJson(base.newBuilder().addPathSegments("api/auth/login/2fa").build(), body)
        return session(o)
    }

    private fun session(o: JSONObject): SignIn {
        if (o.optBoolean("twoFactorRequired")) {
            return SignIn.TwoFactorRequired(o.getString("challenge"))
        }
        csrf = o.optString("csrfToken").ifEmpty { null }
        val user = o.optJSONObject("user")
        return SignIn.Complete(user?.optString("username").orEmpty())
    }

    /**
     * Mints an app token and switches this client over to it.
     *
     * Requires the session from [signIn]; the server refuses this endpoint to
     * token-authenticated callers, which is the whole point of doing it here
     * and then forgetting the password.
     */
    fun createToken(name: String): String {
        val body = JSONObject().put("name", name).put(
            "scopes", org.json.JSONArray(listOf("files:read", "files:write", "shares:write"))
        )
        val o = postJson(base.newBuilder().addPathSegments("api/me/tokens").build(), body)
        val t = o.optJSONObject("token")?.optString("token").orEmpty()
        if (t.isEmpty()) throw IOException("the server returned no token")
        token = t
        return t
    }

    /** Whether this server returns a browser sign-in to this app; older ones refuse. */
    fun supportsBrowserSignIn(): Boolean =
        getJson(base.newBuilder().addPathSegments("api/auth/setup").build()).optBoolean("mobileBrowserSignIn")

    /** Trades the browser's one-time code for an app token. Returns the account's email. */
    fun redeem(signIn: BrowserSignIn, code: String): String {
        val form = FormBody.Builder()
            .add("grant_type", "authorization_code")
            .add("code", code)
            .add("code_verifier", signIn.verifier)
            .add("redirect_uri", BrowserSignIn.REDIRECT)
            .build()
        val url = base.newBuilder().addPathSegments("oauth/desktop/token").build()
        val o = json(call(Request.Builder().url(url).post(form)))
        val t = o.optString("access_token")
        if (t.isEmpty()) throw IOException("the server returned no token")
        token = t
        return o.optString("account")
    }

    /** Drops the session, keeping any app token. */
    fun forgetSession() {
        jar.clear()
        csrf = null
    }

    // ---- spaces and listings -------------------------------------------

    fun spaces(): List<Space> {
        val o = getJson(base.newBuilder().addPathSegments("api/spaces").build())
        // An object rather than a bare array, and decoding it as an array
        // yields nothing without failing -- so read the field by name.
        val arr: JSONArray = o.optJSONArray("spaces") ?: JSONArray()
        return (0 until arr.length()).map { Space.from(arr.getJSONObject(it)) }
    }

    fun createSpace(name: String): Space {
        val url = base.newBuilder().addPathSegments("api/spaces").build()
        return Space.from(postJson(url, JSONObject().put("name", name)))
    }

    fun storage(): StorageSummary {
        val url = base.newBuilder().addPathSegments("api/me/quota").build()
        return StorageSummary.from(getJson(url))
    }

    /** Omit [since] for the current journal position; zero is a real cursor. */
    fun changes(spaceId: String, since: Long? = null, limit: Int = 1000): ChangeFeed {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/changes").apply {
            since?.let { addQueryParameter("since", it.toString()) }
            addQueryParameter("limit", limit.toString())
        }.build()
        return ChangeFeed.from(getJson(url))
    }

    fun list(spaceId: String, path: String, cursor: String = "", limit: Int = 0): Page {
        val url = base.newBuilder()
            .addPathSegments("api/spaces/$spaceId/files")
            .apply {
                if (path.isNotEmpty()) addQueryParameter("path", path)
                if (cursor.isNotEmpty()) addQueryParameter("cursor", cursor)
                if (limit > 0) addQueryParameter("limit", limit.toString())
            }
            .build()
        val o = getJson(url)
        val arr = o.optJSONArray("entries") ?: JSONArray()
        return Page(
            entries = (0 until arr.length()).map { Entry.from(arr.getJSONObject(it)) },
            total = o.optInt("total"),
            nextCursor = o.optString("nextCursor"),
        )
    }

    /** Lists a directory in full, following the cursor. */
    fun listAll(spaceId: String, path: String): List<Entry> {
        val out = mutableListOf<Entry>()
        var cursor = ""
        while (true) {
            val page = list(spaceId, path, cursor)
            out += page.entries
            if (page.nextCursor.isEmpty()) return out
            cursor = page.nextCursor
        }
    }

    fun createFolder(spaceId: String, path: String) {
        // The path is a query parameter and not a body field. The server rejects
        // an absent query path so a mismatched client cannot index the space root.
        val url = base.newBuilder()
            .addPathSegments("api/spaces/$spaceId/folder")
            .addQueryParameter("path", path)
            .build()
        try {
            postJson(url, JSONObject())
        } catch (e: ApiException) {
            // Already there. Two devices backing up to the same day's folder
            // race here constantly, and it is not a failure for either.
            if (!e.isConflict) throw e
        }
    }

    /** Creates an empty file; a 409 [ApiException] means the name is already taken. */
    fun createEmpty(spaceId: String, path: String): Entry {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/file")
            .addQueryParameter("path", path).build()
        val request = Request.Builder().url(url).put(ByteArray(0).toRequestBody(OCTET_STREAM))
            .header("If-None-Match", "*")
        return Entry.from(json(call(request)))
    }

    /** Moves a file or folder to the space's trash. */
    fun delete(spaceId: String, path: String, ifMatch: String = "") {
        val url = base.newBuilder()
            .addPathSegments("api/spaces/$spaceId/file")
            .addQueryParameter("path", path)
            .build()
        try {
            val request = Request.Builder().url(url).delete().apply {
                if (ifMatch.isNotEmpty()) header("If-Match", ifMatch)
            }
            call(request).close()
        } catch (e: ApiException) {
            if (!e.isNotFound) throw e
        }
    }

    /** Moves or renames a file or folder without re-uploading its contents. */
    fun move(spaceId: String, from: String, to: String): Entry {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/move").build()
        return Entry.from(postJson(url, JSONObject().put("from", from).put("to", to)))
    }

    /** Creates a read-only public link and returns its one-time URL. */
    fun createShareLink(spaceId: String, path: String): String {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/links").build()
        val response = postJson(url, JSONObject().put("path", path).put("mode", "read"))
        return response.optString("url").ifEmpty { throw IOException("the server returned no share URL") }
    }

    // ---- ZFS snapshots, read-only ----------------------------------------

    /** The space's snapshots, newest first. */
    fun snapshots(spaceId: String): List<Snapshot> {
        val o = getJson(base.newBuilder().addPathSegments("api/spaces/$spaceId/snapshots").build())
        val arr = o.optJSONArray("snapshots") ?: JSONArray()
        return (0 until arr.length()).map { Snapshot.from(arr.getJSONObject(it)) }
    }

    /** One folder as it was in [snapshot]. Not paged: the server lists the folder whole. */
    fun listSnapshot(spaceId: String, snapshot: String, path: String): List<Entry> {
        val url = snapshotUrl(spaceId, snapshot, "files")
            .apply { if (path.isNotEmpty()) addQueryParameter("path", path) }
            .build()
        val arr = getJson(url).optJSONArray("entries") ?: JSONArray()
        return (0 until arr.length()).map { Entry.from(arr.getJSONObject(it)) }
    }

    /**
     * Opens a file as it was in [snapshot], from [offset] when its ETag is
     * still [ifRange] -- the same resume rules as [openFrom]. A snapshot never
     * changes, so in practice a resume is always honoured.
     */
    fun openSnapshotFrom(spaceId: String, snapshot: String, path: String, offset: Long, ifRange: String?): Response {
        val url = snapshotUrl(spaceId, snapshot, "file").addQueryParameter("path", path).build()
        val b = Request.Builder().url(url).get()
        if (offset > 0 && !ifRange.isNullOrEmpty()) {
            b.header("Range", "bytes=$offset-")
            b.header("If-Range", ifRange)
        }
        return call(b)
    }

    /** Streams several paths from [snapshot] as one zip. The caller closes the body. */
    fun snapshotZip(spaceId: String, snapshot: String, paths: List<String>): ResponseBody {
        val body = JSONObject().put("paths", JSONArray(paths))
        val req = Request.Builder().url(snapshotUrl(spaceId, snapshot, "zip").build())
            .post(body.toString().toRequestBody(JSON))
        return call(req).body ?: throw IOException("empty response body")
    }

    // The name is one encoded segment: snapshot names carry colons, and one
    // with a slash must reach the server as a name it refuses, not a path.
    private fun snapshotUrl(spaceId: String, snapshot: String, leaf: String) = base.newBuilder()
        .addPathSegments("api/spaces/$spaceId/snapshots")
        .addPathSegment(snapshot)
        .addPathSegment(leaf)

    /** Streams several paths as a single zip archive. The caller closes the body. */
    fun zip(spaceId: String, paths: List<String>): ResponseBody {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/zip").build()
        val body = JSONObject().put("paths", JSONArray(paths))
        val req = Request.Builder().url(url).post(body.toString().toRequestBody(JSON))
        return call(req).body ?: throw IOException("empty response body")
    }

    /** Opens a file for reading. The caller closes the body. */
    fun open(spaceId: String, path: String): ResponseBody {
        val url = base.newBuilder()
            .addPathSegments("api/spaces/$spaceId/file")
            .addQueryParameter("path", path)
            .build()
        val res = call(Request.Builder().url(url).get())
        return res.body ?: throw IOException("empty response body")
    }

    /**
     * Opens a file for reading from [offset], as long as it is still the file
     * whose ETag is [ifRange]. The caller closes the response.
     *
     * A 206 continues the earlier bytes. A 200 is the whole file and means the
     * caller must start over: it changed on the server, or its backend cannot
     * seek. The server decides that through If-Range, so a partial download is
     * never completed with bytes from a different version of the file.
     */
    fun openFrom(spaceId: String, path: String, offset: Long, ifRange: String?): Response {
        val url = base.newBuilder()
            .addPathSegments("api/spaces/$spaceId/file")
            .addQueryParameter("path", path)
            .build()
        val b = Request.Builder().url(url).get()
        if (offset > 0 && !ifRange.isNullOrEmpty()) {
            b.header("Range", "bytes=$offset-")
            b.header("If-Range", ifRange)
        }
        return call(b)
    }

    fun hash(spaceId: String, path: String): String {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/hash")
            .addQueryParameter("path", path).build()
        return getJson(url).optString("hash")
    }

    /**
     * Streams a folder-sync write. Unlike resumable uploads, this endpoint can
     * carry If-Match and is therefore the only safe way to replace a tracked file.
     */
    fun write(
        spaceId: String,
        path: String,
        size: Long,
        ifMatch: String = "",
        fork: Boolean = false,
        device: String = "Android",
        open: () -> InputStream,
    ): Entry {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/file")
            .addQueryParameter("path", path).apply {
                if (fork) {
                    addQueryParameter("onConflict", "fork")
                    addQueryParameter("device", device.take(32))
                }
            }.build()
        val body = object : RequestBody() {
            override fun contentType() = OCTET_STREAM
            override fun contentLength() = size
            override fun writeTo(sink: BufferedSink) {
                open().use { input -> sink.writeAll(input.source()) }
            }
        }
        val request = Request.Builder().url(url).put(body)
        if (ifMatch.isNotEmpty()) request.header("If-Match", ifMatch)
        return Entry.from(json(call(request)))
    }

    /**
     * Fetches a thumbnail, or null when the server has no preview for this
     * format -- HEIC and camera RAW, mostly, which is a stated gap and not an
     * error worth showing the user a broken icon for.
     */
    fun thumbnail(spaceId: String, path: String, size: Int): ByteArray? {
        val url = base.newBuilder()
            .addPathSegments("api/spaces/$spaceId/thumb")
            .addQueryParameter("path", path)
            .addQueryParameter("size", size.toString())
            .build()
        return try {
            call(Request.Builder().url(url).get()).use { it.body?.bytes() }
        } catch (e: ApiException) {
            if (e.isUnsupportedMedia || e.isNotFound) null else throw e
        }
    }

    // ---- uploads --------------------------------------------------------

    fun beginUpload(spaceId: String, path: String, size: Long): Upload {
        val url = base.newBuilder().addPathSegments("api/spaces/$spaceId/uploads").build()
        val o = postJson(url, JSONObject().put("path", path).put("size", size))
        return Upload.from(o)
    }

    fun uploadStatus(uploadId: String): Upload {
        val url = base.newBuilder().addPathSegments("api/uploads/$uploadId").build()
        return Upload.from(getJson(url))
    }

    /**
     * Sends one chunk and reports the server's new offset.
     *
     * A 409 means the offset was not the one the server holds. It is returned
     * rather than thrown from a lower level so the caller resumes from
     * [Upload.received] instead of retrying the same wrong write.
     */
    fun uploadChunk(uploadId: String, offset: Long, chunk: ByteArray, length: Int): Upload {
        val url = base.newBuilder().addPathSegments("api/uploads/$uploadId").build()
        val body = chunk.toRequestBody(OCTET_STREAM, 0, length)
        val req = Request.Builder().url(url)
            .patch(body)
            .header("Upload-Offset", offset.toString())
        return try {
            Upload.from(json(call(req)))
        } catch (e: ApiException) {
            if (e.isConflict) uploadStatus(uploadId) else throw e
        }
    }

    fun completeUpload(uploadId: String): Entry {
        val url = base.newBuilder().addPathSegments("api/uploads/$uploadId/complete").build()
        return Entry.from(postJson(url, JSONObject()))
    }

    fun abortUpload(uploadId: String) {
        val url = base.newBuilder().addPathSegments("api/uploads/$uploadId").build()
        try {
            call(Request.Builder().url(url).delete()).close()
        } catch (e: ApiException) {
            if (!e.isNotFound) throw e
        }
    }

    /**
     * Sends a request the note editor's page asked for, with this client's
     * token. Unlike every other call it does not throw on an error status: the
     * page needs a 412's body to offer "keep both". The caller decides what is
     * allowed ([app.fileyard.notes.NoteBridgePolicy]); this only refuses a
     * path that would leave the server. The response must be closed.
     */
    fun raw(method: String, encodedPath: String, encodedQuery: String?, headers: Map<String, String>, body: ByteArray?): Response {
        val url = base.newBuilder()
            .addEncodedPathSegments(encodedPath.trimStart('/'))
            .encodedQuery(encodedQuery)
            .build()
        if (url.host != base.host || url.port != base.port) throw IOException("refusing a request off the server")
        val needsBody = method in setOf("POST", "PUT", "PATCH")
        val type = headers.entries.firstOrNull { it.key.equals("content-type", true) }?.value?.toMediaTypeOrNull()
        val b = Request.Builder().url(url).method(method,
            if (needsBody) (body ?: ByteArray(0)).toRequestBody(type ?: OCTET_STREAM) else null)
        headers.forEach { (k, v) -> b.header(k, v) }
        token?.let { b.header("Authorization", "Bearer $it") }
        b.header("User-Agent", USER_AGENT)
        return http.newCall(b.build()).execute()
    }

    // ---- plumbing -------------------------------------------------------

    private fun getJson(url: HttpUrl): JSONObject = json(call(Request.Builder().url(url).get()))

    private fun postJson(url: HttpUrl, body: JSONObject): JSONObject {
        val req = Request.Builder().url(url).post(body.toString().toRequestBody(JSON))
        return json(call(req))
    }

    private fun call(b: Request.Builder): Response {
        token?.let { b.header("Authorization", "Bearer $it") }
        // A cookie-authenticated write needs the CSRF token; a bearer one is
        // exempt and the server keys that exemption on the header alone.
        if (token == null) csrf?.let { b.header("X-CSRF-Token", it) }
        b.header("User-Agent", USER_AGENT)

        val res = try {
            http.newCall(b.build()).execute()
        } catch (e: IOException) {
            throw ConnectionException(e)
        }
        if (!res.isSuccessful) {
            var response: JSONObject? = null
            val detail = try {
                res.body?.string()?.let { JSONObject(it) }?.also { response = it }?.optString("error").orEmpty()
            } catch (_: Exception) {
                ""
            }
            res.close()
            throw ApiException(res.code, detail, response)
        }
        return res
    }

    private fun json(res: Response): JSONObject = res.use {
        val text = try {
            it.body?.string().orEmpty()
        } catch (e: IOException) {
            throw ConnectionException(e)
        }
        if (text.isEmpty()) JSONObject() else JSONObject(text)
    }

    private class MemoryCookieJar : CookieJar {
        private val cookies = mutableMapOf<String, Cookie>()

        @Synchronized
        override fun saveFromResponse(url: HttpUrl, cookies: List<Cookie>) {
            for (c in cookies) this.cookies[c.name] = c
        }

        @Synchronized
        override fun loadForRequest(url: HttpUrl): List<Cookie> = cookies.values.toList()

        @Synchronized
        fun clear() = cookies.clear()
    }

    companion object {
        private val JSON = "application/json; charset=utf-8".toMediaType()
        private val OCTET_STREAM = "application/octet-stream".toMediaType()
        private const val USER_AGENT = "FileYard-Android"

        /**
         * Turns what a person types into a base URL.
         *
         * `192.168.1.10:8080` is what a homelab user will enter, and rejecting
         * it for want of a scheme is a bad first five seconds. http is assumed
         * only when no scheme is given, never substituted for a stated https.
         */
        fun normalize(input: String): HttpUrl {
            var s = input.trim().trimEnd('/')
            if (s.isEmpty()) throw IllegalArgumentException("enter a server address")
            if (!s.startsWith("http://") && !s.startsWith("https://")) s = "http://$s"
            return s.toHttpUrlOrNull() ?: throw IllegalArgumentException("that is not a valid address")
        }
    }
}
