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
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Card
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import app.fileyard.Prefs
import app.fileyard.backup.Naming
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
        setContent {
            MaterialTheme {
                Surface {
                    ShareScreen(uris, ::finish)
                }
            }
        }
    }

    private fun incoming(intent: Intent): List<Uri> = when (intent.action) {
        Intent.ACTION_SEND ->
            listOfNotNull(intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java))
        Intent.ACTION_SEND_MULTIPLE ->
            intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java).orEmpty()
        else -> emptyList()
    }
}

@Composable
private fun ShareScreen(uris: List<Uri>, done: () -> Unit) {
    val context = androidx.compose.ui.platform.LocalContext.current
    val prefs = remember { Prefs(context) }
    val scope = rememberCoroutineScope()

    var spaces by remember { mutableStateOf<List<Space>>(emptyList()) }
    var status by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(true) }

    androidx.compose.runtime.LaunchedEffect(Unit) {
        if (!prefs.signedIn) {
            status = "Sign in to FileYard first."
            busy = false
            return@LaunchedEffect
        }
        try {
            spaces = withContext(Dispatchers.IO) { FileYardClient(prefs.serverUrl, prefs.token).spaces() }
        } catch (e: Exception) {
            status = e.message
        }
        busy = false
    }

    Column(
        Modifier
            .fillMaxSize()
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text(
            if (uris.size == 1) "Send 1 file to" else "Send ${uris.size} files to",
            style = MaterialTheme.typography.titleLarge,
        )
        if (busy) CircularProgressIndicator()
        status?.let { Text(it) }

        spaces.forEach { space ->
            Card(
                Modifier
                    .fillMaxWidth()
                    .clickable(enabled = !busy) {
                        busy = true
                        scope.launch {
                            status = try {
                                val n = withContext(Dispatchers.IO) { send(context, prefs, space, uris) }
                                "Sent $n to ${space.name}."
                            } catch (e: Exception) {
                                e.message ?: "Upload failed."
                            }
                            busy = false
                            done()
                        }
                    }
            ) {
                Text(space.name, Modifier.padding(16.dp))
            }
        }
    }
}

/** Uploads the shared files into [space] and reports how many landed. */
private fun send(
    context: android.content.Context,
    prefs: Prefs,
    space: Space,
    uris: List<Uri>,
): Int {
    val client = FileYardClient(prefs.serverUrl, prefs.token)
    val uploader = Uploader(client)
    val resolver = context.contentResolver

    val folder = SHARED_FOLDER
    client.createFolder(space.id, folder)
    val existing = client.listAll(space.id, folder).associate { it.name to it.size }.toMutableMap()

    var sent = 0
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
        if (size < 0) throw IOException("$name: the app that shared this did not say how large it is")

        val unique = Naming.uniqueName(Naming.sanitize(name), size, existing)
        if (existing[unique] == size) {
            sent++
            continue
        }

        uploader.upload(space.id, "$folder/$unique", size) {
            resolver.openInputStream(uri) ?: throw IOException("cannot read $name")
        }
        existing[unique] = size
        sent++
    }
    return sent
}

private const val SHARED_FOLDER = "Shared"
