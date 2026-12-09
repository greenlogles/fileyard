package app.fileyard.ui

import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.provider.OpenableColumns
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.TextButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.core.content.IntentCompat
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import app.fileyard.Prefs
import app.fileyard.backup.Naming
import app.fileyard.net.ApiException
import app.fileyard.net.Entry
import app.fileyard.net.FileYardClient
import app.fileyard.net.Space
import app.fileyard.net.Uploader
import java.io.IOException

/**
 * "Share to FileYard" from any app.
 *
 * A separate activity rather than a mode of the main one: the OS launches this
 * with someone else's content and no expectation that the app was already
 * running, and keeping it apart means a share can never land the user in the
 * middle of the browser or the sign-in flow.
 *
 * Uploads run in this activity's scope, so backing out cancels them. That is
 * the right trade for a handful of files chosen deliberately -- unlike the
 * camera-roll backup, which must survive the app being gone entirely.
 */
class ShareActivity : ComponentActivity() {

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)

        val uris = incoming(intent)
        val linkOnly = uris.isEmpty() && !intent.getStringExtra(Intent.EXTRA_TEXT).isNullOrBlank()
        setContent {
            FileYardTheme {
                Surface {
                    ShareScreen(uris, linkOnly, ::finish)
                }
            }
        }
    }

    // IntentCompat because the typed getParcelableExtra is API 33 and minSdk
    // is 29. ClipData as a fallback because some senders attach the file
    // there and leave EXTRA_STREAM empty.
    private fun incoming(intent: Intent): List<Uri> {
        val extra = when (intent.action) {
            Intent.ACTION_SEND ->
                listOfNotNull(IntentCompat.getParcelableExtra(intent, Intent.EXTRA_STREAM, Uri::class.java))
            Intent.ACTION_SEND_MULTIPLE ->
                IntentCompat.getParcelableArrayListExtra(intent, Intent.EXTRA_STREAM, Uri::class.java).orEmpty()
            else -> return emptyList()
        }
        if (extra.isNotEmpty()) return extra
        val clip = intent.clipData ?: return emptyList()
        return (0 until clip.itemCount).mapNotNull { clip.getItemAt(it).uri }
    }
}

/** A folder in a space; [path] is empty for the space root. */
private data class Destination(val space: Space, val path: String) {
    val label: String get() = if (path.isEmpty()) space.name else "${space.name} / $path"
}

@Composable
private fun ShareScreen(uris: List<Uri>, linkOnly: Boolean, done: () -> Unit) {
    val context = LocalContext.current
    val prefs = remember { Prefs(context) }
    val scope = rememberCoroutineScope()

    var spaces by remember { mutableStateOf<List<Space>>(emptyList()) }
    // null while choosing a space; otherwise the folder being browsed.
    var at by remember { mutableStateOf<Destination?>(null) }
    var folders by remember { mutableStateOf<List<Entry>?>(null) }
    var status by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(true) }
    var finished by remember { mutableStateOf(false) }

    LaunchedEffect(Unit) {
        if (uris.isEmpty()) {
            // Chrome's PDF viewer, among others, shares the page address
            // rather than the document.
            status = if (linkOnly) {
                "That app shared a link, not a file. Download it first, then share it from Files or Downloads."
            } else {
                "Nothing to send: the app that shared this did not include a file."
            }
            busy = false
            finished = true
            return@LaunchedEffect
        }
        if (!prefs.signedIn) {
            status = "Sign in to FileYard first."
            busy = false
            return@LaunchedEffect
        }
        try {
            // A viewer cannot upload; offering the space would only end in a refusal.
            spaces = withContext(Dispatchers.IO) { FileYardClient(prefs.serverUrl, prefs.token).spaces() }
                .filter { it.role != "viewer" }
            // Open where the last share went, still one tap away from sending,
            // so the destination is always on screen before anything is sent.
            spaces.firstOrNull { it.id == prefs.shareSpaceId }?.let { at = Destination(it, prefs.shareFolder) }
        } catch (e: Exception) {
            status = e.message
        }
        busy = false
    }

    LaunchedEffect(at) {
        val dest = at ?: return@LaunchedEffect
        folders = null
        folders = try {
            withContext(Dispatchers.IO) {
                FileYardClient(prefs.serverUrl, prefs.token).listAll(dest.space.id, dest.path)
            }.filter { it.isDir }.sortedBy { it.name.lowercase() }
        } catch (e: ApiException) {
            if (e.isNotFound && dest.path.isNotEmpty()) {
                // Moved or deleted since the last share. Never recreate it
                // silently: that would undo someone's delete.
                status = "${dest.label} no longer exists."
                at = Destination(dest.space, "")
                return@LaunchedEffect
            }
            status = e.message
            emptyList()
        } catch (e: Exception) {
            status = e.message
            emptyList()
        }
    }

    Column(
        Modifier
            .fillMaxSize()
            .safeDrawingPadding()
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        if (uris.isNotEmpty()) {
            Text(
                if (uris.size == 1) "Send 1 file" else "Send ${uris.size} files",
                style = MaterialTheme.typography.titleLarge,
            )
        }
        if (busy) CircularProgressIndicator()
        status?.let { Text(it) }
        if (finished) {
            TextButton(onClick = done) { Text("Close") }
            return@Column
        }

        val dest = at
        if (dest == null) {
            if (spaces.isNotEmpty()) Text("Choose a space", style = MaterialTheme.typography.titleMedium)
            LazyColumn(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                items(spaces, key = { it.id }) { space ->
                    Card(
                        Modifier
                            .fillMaxWidth()
                            .clickable(enabled = !busy) {
                                status = null
                                at = Destination(space, "")
                            }
                    ) {
                        Text(space.name, Modifier.padding(16.dp))
                    }
                }
            }
            return@Column
        }

        Row(verticalAlignment = Alignment.CenterVertically) {
            TextButton(enabled = !busy, onClick = {
                status = null
                at = if (dest.path.isEmpty()) null else Destination(dest.space, dest.path.substringBeforeLast('/', ""))
            }) { Text(if (dest.path.isEmpty()) "‹ Spaces" else "‹ Up") }
            Text(dest.label, style = MaterialTheme.typography.titleMedium)
        }
        Button(
            modifier = Modifier.fillMaxWidth(),
            enabled = !busy,
            onClick = {
                busy = true
                status = null
                scope.launch {
                    status = try {
                        val r = withContext(Dispatchers.IO) { send(context, prefs, dest, uris) }
                        prefs.shareSpaceId = dest.space.id
                        prefs.shareFolder = dest.path
                        buildString {
                            append("Sent ${r.uploaded} to ${dest.label}.")
                            if (r.alreadyThere > 0) append(" ${r.alreadyThere} already there with the same name and size, not sent again.")
                        }
                    } catch (e: Exception) {
                        e.message ?: "Upload failed."
                    }
                    busy = false
                    finished = true
                }
            },
        ) { Text("Send here") }

        when (val list = folders) {
            null -> CircularProgressIndicator()
            else -> LazyColumn(Modifier.weight(1f)) {
                items(list, key = { it.path }) { f ->
                    Text(
                        "📁  ${f.name}",
                        Modifier
                            .fillMaxWidth()
                            .clickable(enabled = !busy) {
                                status = null
                                at = Destination(dest.space, f.path)
                            }
                            .padding(vertical = 14.dp, horizontal = 4.dp),
                    )
                }
            }
        }
    }
}

private class SendResult(val uploaded: Int, val alreadyThere: Int)

/** Uploads the shared files into [dest]. */
private fun send(
    context: android.content.Context,
    prefs: Prefs,
    dest: Destination,
    uris: List<Uri>,
): SendResult {
    val client = FileYardClient(prefs.serverUrl, prefs.token)
    val uploader = Uploader(client)
    val resolver = context.contentResolver

    val existing = client.listAll(dest.space.id, dest.path)
        .filter { !it.isDir }.associate { it.name to it.size }.toMutableMap()

    var uploaded = 0
    var alreadyThere = 0
    for (uri in uris) {
        // A shared URI carries a display name and size and nothing else
        // dependable -- no path, and no guarantee the provider is a file at
        // all. The size is what the resumable upload must declare up front,
        // so a provider that will not report one cannot be sent this way.
        var name = "shared"
        var size = -1L
        resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)
            ?.use { c ->
                if (c.moveToFirst()) {
                    val n = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    val s = c.getColumnIndex(OpenableColumns.SIZE)
                    if (n >= 0 && !c.isNull(n)) name = c.getString(n)
                    if (s >= 0 && !c.isNull(s)) size = c.getLong(s)
                }
            }
        if (size < 0) {
            size = try {
                resolver.openAssetFileDescriptor(uri, "r")?.use { it.length } ?: -1L
            } catch (e: Exception) {
                -1L
            }
        }
        if (size < 0) throw IOException("$name: the app that shared this did not say how large it is")

        val unique = Naming.uniqueName(Naming.sanitize(name), size, existing)
        if (existing[unique] == size) {
            alreadyThere++
            continue
        }

        val path = if (dest.path.isEmpty()) unique else "${dest.path}/$unique"
        uploader.upload(dest.space.id, path, size) {
            resolver.openInputStream(uri) ?: throw IOException("cannot read $name")
        }
        existing[unique] = size
        uploaded++
    }
    return SendResult(uploaded, alreadyThere)
}
