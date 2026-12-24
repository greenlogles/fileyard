package app.fileyard.net

import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import org.json.JSONObject
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.Base64

/**
 * A sign-in that is under way in the browser (RFC 8252 with PKCE).
 *
 * The server's own web login does the authenticating, so a password, a second
 * factor or single sign-on all work without this app knowing about any of
 * them. The browser comes back to [REDIRECT] with a one-time code.
 *
 * Another app can claim the same address and see that code. It cannot use it:
 * redeeming needs [verifier], which only this app has.
 */
data class BrowserSignIn(val server: String, val state: String, val verifier: String) {

    fun authorizeUrl(device: String): String {
        val challenge = B64.encodeToString(MessageDigest.getInstance("SHA-256").digest(verifier.toByteArray()))
        return FileYardClient.normalize(server).newBuilder()
            .addPathSegments("oauth/desktop/authorize")
            .addQueryParameter("redirect_uri", REDIRECT)
            .addQueryParameter("state", state)
            .addQueryParameter("code_challenge", challenge)
            .addQueryParameter("code_challenge_method", "S256")
            .addQueryParameter("device", device)
            .build().toString()
    }

    sealed interface Result {
        data class Code(val code: String) : Result
        data object Refused : Result
        /** Not an answer to this sign-in: a stale link, or another app calling. */
        data object Foreign : Result
    }

    fun read(redirect: String): Result {
        if (!redirect.startsWith("$REDIRECT?")) return Result.Foreign
        // HttpUrl only parses http; the query is all that is needed from it.
        val url = "http://redirect/${redirect.removePrefix(REDIRECT)}".toHttpUrlOrNull() ?: return Result.Foreign
        if (url.queryParameter("state") != state) return Result.Foreign
        val code = url.queryParameter("code")
        return if (code.isNullOrEmpty()) Result.Refused else Result.Code(code)
    }

    fun toJson(): String =
        JSONObject().put("server", server).put("state", state).put("verifier", verifier).toString()

    companion object {
        /** The server accepts exactly this; the manifest declares its scheme. */
        const val REDIRECT = "app.fileyard:/oauth"

        private val B64 = Base64.getUrlEncoder().withoutPadding()

        fun start(server: String) = BrowserSignIn(server, random(), random())

        fun fromJson(raw: String): BrowserSignIn? = try {
            val o = JSONObject(raw)
            BrowserSignIn(o.getString("server"), o.getString("state"), o.getString("verifier"))
        } catch (_: org.json.JSONException) { null }

        private fun random(): String = B64.encodeToString(ByteArray(32).also { SecureRandom().nextBytes(it) })
    }
}
