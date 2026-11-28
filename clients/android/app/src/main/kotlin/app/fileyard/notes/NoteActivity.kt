package app.fileyard.notes

import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.print.PrintAttributes
import android.print.PrintManager
import android.util.Base64
import android.webkit.JavascriptInterface
import android.webkit.MimeTypeMap
import android.webkit.ValueCallback
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.addCallback
import androidx.activity.result.contract.ActivityResultContracts
import app.fileyard.OpenCache
import app.fileyard.Prefs
import app.fileyard.net.FileYardClient
import org.json.JSONObject
import java.io.ByteArrayInputStream
import java.io.IOException
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors

/**
 * The Markdown note editor: the web UI's own editor, shipped in the APK's
 * assets and hosted in a WebView, so a note behaves the same on both.
 *
 * The page is served from [ORIGIN] (the address Android reserves for app
 * assets) and never sees the app token. Its GET requests are intercepted and
 * sent from here; its writes come through [Bridge]; both pass
 * [NoteBridgePolicy], which confines it to the note's own space. Navigation
 * away from [ORIGIN] is refused and handed to the browser instead.
 */
class NoteActivity : ComponentActivity() {
    private lateinit var web: WebView
    private lateinit var client: FileYardClient
    private lateinit var spaceId: String
    private val io: ExecutorService = Executors.newFixedThreadPool(4)
    private var fileCallback: ValueCallback<Array<Uri>>? = null
    // Held so the print job's WebView is not collected mid-print.
    private var printView: WebView? = null

    private val pickImage = registerForActivityResult(ActivityResultContracts.GetContent()) { uri ->
        fileCallback?.onReceiveValue(if (uri != null) arrayOf(uri) else arrayOf())
        fileCallback = null
    }

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val prefs = Prefs(this)
        spaceId = intent.getStringExtra(EXTRA_SPACE).orEmpty()
        val path = intent.getStringExtra(EXTRA_PATH).orEmpty()
        if (!prefs.signedIn || spaceId.isEmpty() || path.isEmpty()) { finish(); return }
        client = FileYardClient(prefs.serverUrl, prefs.token)

        web = WebView(this).apply {
            settings.javaScriptEnabled = true
            // The editor keeps the last image destination in localStorage.
            settings.domStorageEnabled = true
            settings.allowFileAccess = false
            settings.allowContentAccess = false
            settings.setSupportMultipleWindows(false)
            webViewClient = PageClient()
            webChromeClient = object : WebChromeClient() {
                override fun onShowFileChooser(view: WebView, callback: ValueCallback<Array<Uri>>, params: FileChooserParams): Boolean {
                    fileCallback?.onReceiveValue(arrayOf())
                    fileCallback = callback
                    pickImage.launch("image/*")
                    return true
                }
            }
            addJavascriptInterface(Bridge(), "FileYardAndroid")
        }
        setContentView(web)

        val hash = Uri.Builder()
            .appendQueryParameter("space", spaceId)
            .appendQueryParameter("path", path)
            .appendQueryParameter("name", intent.getStringExtra(EXTRA_NAME).orEmpty())
            .appendQueryParameter("size", intent.getLongExtra(EXTRA_SIZE, 0).toString())
            .appendQueryParameter("etag", intent.getStringExtra(EXTRA_ETAG).orEmpty())
            .appendQueryParameter("edit", if (intent.getBooleanExtra(EXTRA_EDIT, false)) "1" else "0")
            .build().encodedQuery
        web.loadUrl("$ORIGIN/notes/notes-android.html#$hash")

        // Back saves first; a note that cannot be saved stays open with the
        // reason on screen. Before the page has loaded there is nothing to save.
        onBackPressedDispatcher.addCallback(this) {
            web.evaluateJavascript("(function(){if(window.fyBack){window.fyBack();return 1}return 0})()") {
                if (it != "1") finish()
            }
        }
    }

    override fun onPause() {
        super.onPause()
        if (::web.isInitialized) web.evaluateJavascript("window.fyFlush && window.fyFlush()", null)
    }

    override fun onDestroy() {
        if (::web.isInitialized) web.destroy()
        printView?.destroy()
        io.shutdownNow()
        super.onDestroy()
    }

    private inner class PageClient : WebViewClient() {
        override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
            val url = request.url
            if (url.scheme == "https" && url.host == HOST) return false
            openExternal(url.toString())
            return true
        }

        override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest): WebResourceResponse? =
            intercept(request)
    }

    private fun intercept(request: WebResourceRequest): WebResourceResponse? {
        val url = request.url
        // Images a note links on the web load as they would in a browser.
        if (url.host != HOST) return null
        val path = url.encodedPath.orEmpty()
        if (path.startsWith("/notes/")) return asset(path.removePrefix("/notes/"))
        if (request.method != "GET" || !NoteBridgePolicy.allowed("GET", path, spaceId)) return status(403, "Forbidden")
        var res: okhttp3.Response? = null
        return try {
            res = client.raw("GET", path, url.encodedQuery, emptyMap(), null)
            val type = res.header("Content-Type")?.substringBefore(';')?.trim() ?: "application/octet-stream"
            val headers = res.headers.names().filterNot { it.equals("Set-Cookie", true) }.associateWith { res.header(it).orEmpty() }
            // Streamed rather than buffered: a photo in a note can be large.
            WebResourceResponse(type, null, res.code, res.message.ifEmpty { if (res.isSuccessful) "OK" else "Error" },
                headers, res.body?.byteStream() ?: ByteArrayInputStream(ByteArray(0)))
        } catch (e: Exception) {
            // IOException, or a 3xx that WebResourceResponse refuses to carry.
            res?.close()
            status(502, "Bad Gateway")
        }
    }

    private fun asset(name: String): WebResourceResponse {
        if (name.split('/').any { it.isEmpty() || it == ".." }) return status(404, "Not Found")
        return try {
            val ext = name.substringAfterLast('.', "")
            val type = when (ext) {
                "js", "mjs" -> "text/javascript"
                "html" -> "text/html"
                "css" -> "text/css"
                else -> MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: "application/octet-stream"
            }
            WebResourceResponse(type, "utf-8", assets.open("notes/$name"))
        } catch (_: IOException) {
            status(404, "Not Found")
        }
    }

    private fun status(code: Int, reason: String) =
        WebResourceResponse("text/plain", "utf-8", code, reason, emptyMap(), ByteArrayInputStream(ByteArray(0)))

    private fun openExternal(url: String) {
        if (!NoteBridgePolicy.isExternalLink(url)) return
        runOnUiThread {
            try {
                startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
            } catch (_: Exception) {
                Toast.makeText(this, "No app can open this link", Toast.LENGTH_SHORT).show()
            }
        }
    }

    /** Called from page script, on a binder thread. Everything is validated here. */
    private inner class Bridge {
        @JavascriptInterface
        fun request(id: String, method: String, url: String, headersJson: String, bodyBase64: String) {
            io.execute {
                val q = url.indexOf('?')
                val path = if (q >= 0) url.substring(0, q) else url
                val query = if (q >= 0) url.substring(q + 1) else null
                if (!NoteBridgePolicy.allowed(method, path, spaceId)) {
                    resolve(id, 403, "{}", Base64.encodeToString("""{"error":"not allowed from the note editor"}""".toByteArray(), Base64.NO_WRAP))
                    return@execute
                }
                try {
                    val headers = JSONObject(headersJson.ifEmpty { "{}" }).let { o -> o.keys().asSequence().associateWith { o.getString(it) } }
                    val body = if (bodyBase64.isEmpty()) null else Base64.decode(bodyBase64, Base64.DEFAULT)
                    client.raw(method.uppercase(), path, query, NoteBridgePolicy.forwardable(headers), body).use { res ->
                        val out = JSONObject()
                        res.headers.names().filterNot { it.equals("Set-Cookie", true) }.forEach { out.put(it, res.header(it)) }
                        val bytes = res.body?.bytes() ?: ByteArray(0)
                        resolve(id, res.code, out.toString(), Base64.encodeToString(bytes, Base64.NO_WRAP))
                    }
                } catch (e: Exception) {
                    resolve(id, 0, "{}", "")
                }
            }
        }

        @JavascriptInterface
        fun openExternal(url: String) = this@NoteActivity.openExternal(url)

        @JavascriptInterface
        fun openFile(path: String) {
            io.execute {
                try {
                    val name = path.substringAfterLast('/')
                    val uri = client.open(spaceId, path).use { body ->
                        OpenCache.save(this@NoteActivity, spaceId, path, System.currentTimeMillis().toString(), name, body.byteStream())
                    }
                    val type = MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substringAfterLast('.', "").lowercase())
                        ?: "application/octet-stream"
                    runOnUiThread {
                        try {
                            startActivity(Intent.createChooser(Intent(Intent.ACTION_VIEW)
                                .setDataAndType(uri, type).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION), "Open file"))
                        } catch (_: Exception) {
                            Toast.makeText(this@NoteActivity, "No installed app can open this file", Toast.LENGTH_SHORT).show()
                        }
                    }
                } catch (_: Exception) {
                    runOnUiThread { Toast.makeText(this@NoteActivity, "Could not open the file", Toast.LENGTH_SHORT).show() }
                }
            }
        }

        /**
         * Export: the rendered note goes to Android's print framework, whose
         * "Save as PDF" is the PDF. The document is loaded with script off, so
         * nothing in it runs; its images load through the same interception.
         */
        @JavascriptInterface
        fun print(title: String, html: String) {
            runOnUiThread {
                printView?.destroy()
                val pv = WebView(this@NoteActivity)
                pv.settings.javaScriptEnabled = false
                pv.settings.allowFileAccess = false
                pv.settings.allowContentAccess = false
                pv.webViewClient = object : WebViewClient() {
                    override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest) = true
                    override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest) = intercept(request)
                    override fun onPageFinished(view: WebView, url: String?) {
                        val pm = getSystemService(Context.PRINT_SERVICE) as PrintManager
                        val job = title.ifBlank { "Note" }
                        pm.print(job, view.createPrintDocumentAdapter(job), PrintAttributes.Builder().build())
                    }
                }
                printView = pv
                pv.loadDataWithBaseURL("$ORIGIN/notes/", html, "text/html", "utf-8", null)
            }
        }

        @JavascriptInterface
        fun closed() {
            runOnUiThread { finish() }
        }
    }

    private fun resolve(id: String, status: Int, headersJson: String, bodyBase64: String) {
        runOnUiThread {
            if (isDestroyed) return@runOnUiThread
            web.evaluateJavascript(
                "window.__fyResolve && window.__fyResolve(${JSONObject.quote(id)}, $status, " +
                    "${JSONObject.quote(headersJson)}, ${JSONObject.quote(bodyBase64)})", null)
        }
    }

    companion object {
        private const val HOST = "appassets.androidplatform.net"
        private const val ORIGIN = "https://$HOST"
        private const val EXTRA_SPACE = "space"
        private const val EXTRA_PATH = "path"
        private const val EXTRA_NAME = "name"
        private const val EXTRA_SIZE = "size"
        private const val EXTRA_ETAG = "etag"
        private const val EXTRA_EDIT = "edit"

        fun isNote(name: String) = listOf(".md", ".markdown", ".txt").any { name.endsWith(it, true) }

        fun intent(context: Context, spaceId: String, path: String, name: String, size: Long, etag: String, canEdit: Boolean) =
            Intent(context, NoteActivity::class.java)
                .putExtra(EXTRA_SPACE, spaceId)
                .putExtra(EXTRA_PATH, path)
                .putExtra(EXTRA_NAME, name)
                .putExtra(EXTRA_SIZE, size)
                .putExtra(EXTRA_ETAG, etag)
                .putExtra(EXTRA_EDIT, canEdit)
    }
}
