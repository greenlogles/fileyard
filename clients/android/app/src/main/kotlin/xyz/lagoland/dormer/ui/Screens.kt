package xyz.lagoland.dormer.ui

import android.content.Intent
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.automirrored.outlined.InsertDriveFile
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.People
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import xyz.lagoland.dormer.net.Entry
import xyz.lagoland.dormer.net.Space

@Composable
fun SignInScreen(vm: AppViewModel) {
    var url by remember { mutableStateOf(vm.prefs.serverUrl) }
    var email by remember { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var code by remember { mutableStateOf("") }
    val needsCode = vm.challenge != null

    Column(
        Modifier
            .fillMaxSize()
            .padding(24.dp)
            .verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text("Dormer", style = MaterialTheme.typography.headlineMedium)
        Text(
            "Sign in once. The app stores an access token for this device, not your password — revoke it from the web UI any time.",
            style = MaterialTheme.typography.bodySmall,
        )
        Spacer(Modifier.height(8.dp))

        if (!needsCode) {
            OutlinedTextField(
                value = url,
                onValueChange = { url = it },
                label = { Text("Server address") },
                placeholder = { Text("192.168.1.10:8080") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = email,
                onValueChange = { email = it },
                label = { Text("Email") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Email),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = password,
                onValueChange = { password = it },
                label = { Text("Password") },
                singleLine = true,
                visualTransformation = PasswordVisualTransformation(),
                keyboardOptions = KeyboardOptions(
                    keyboardType = KeyboardType.Password,
                    imeAction = ImeAction.Done,
                ),
                modifier = Modifier.fillMaxWidth(),
            )
            Button(
                onClick = { vm.signIn(url, email, password) },
                enabled = !vm.busy && url.isNotBlank() && email.isNotBlank() && password.isNotBlank(),
                modifier = Modifier.fillMaxWidth(),
            ) { Text("Sign in") }
        } else {
            Text("Enter the code from your authenticator app.")
            OutlinedTextField(
                value = code,
                onValueChange = { code = it },
                label = { Text("Six-digit code") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.NumberPassword),
                modifier = Modifier.fillMaxWidth(),
            )
            Button(
                onClick = { vm.verifyTwoFactor(code.trim()) },
                enabled = !vm.busy && code.isNotBlank(),
                modifier = Modifier.fillMaxWidth(),
            ) { Text("Verify") }
        }

        if (vm.busy) CircularProgressIndicator()
        vm.error?.let {
            Text(it, color = MaterialTheme.colorScheme.error)
        }
    }
}

@Composable
fun HomeScreen(vm: AppViewModel) {
    val prefs = vm.prefs

    Column(
        Modifier
            .fillMaxSize()
            .padding(20.dp)
            .verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column {
                Text("Files", style = MaterialTheme.typography.headlineMedium)
                Text(
                    prefs.serverUrl,
                    style = MaterialTheme.typography.bodySmall,
                )
                // Which build this is. Every CI run produces an APK that looks
                // identical on the device otherwise, and a bug report against "the
                // Android app" is not worth much without it.
                Text(
                    "Version ${xyz.lagoland.dormer.BuildConfig.VERSION_NAME}",
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            IconButton(onClick = { vm.openSettings() }) {
                Icon(Icons.Outlined.Settings, contentDescription = "Backup settings")
            }
        }

        Text("Spaces", style = MaterialTheme.typography.titleMedium)
        vm.spaces.forEach { space ->
            Card(
                Modifier
                    .fillMaxWidth()
                    .clickable { vm.open(space, "") }
            ) {
                Row(
                    Modifier.padding(16.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(16.dp),
                ) {
                    Icon(
                        if (space.isPersonal) Icons.Outlined.Folder else Icons.Outlined.People,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.size(32.dp),
                    )
                    Column(Modifier.weight(1f)) {
                        Text(space.name, style = MaterialTheme.typography.titleSmall)
                        Text(
                            if (space.isPersonal) "Personal space" else "${space.role.replaceFirstChar { it.uppercase() }} access",
                            style = MaterialTheme.typography.bodySmall,
                        )
                    }
                }
            }
        }

        if (vm.busy) CircularProgressIndicator()
        vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error) }

        Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
            OutlinedButton(onClick = { vm.refresh() }) {
                Icon(Icons.Outlined.Refresh, contentDescription = null)
                Text(" Refresh")
            }
            Spacer(Modifier.weight(1f))
            Text(prefs.username, style = MaterialTheme.typography.bodySmall)
            TextButton(onClick = { vm.signOut() }) { Text("Sign out") }
        }
    }
}

@Composable
fun SettingsScreen(vm: AppViewModel, onRequestPermissions: () -> Unit, onBack: () -> Unit) {
    val prefs = vm.prefs
    var wifiOnly by remember { mutableStateOf(prefs.wifiOnly) }
    var video by remember { mutableStateOf(prefs.includeVideo) }
    var folder by remember { mutableStateOf(prefs.backupFolder) }
    var pickingSpace by remember { mutableStateOf(false) }

    Column(
        Modifier
            .fillMaxSize()
            .padding(20.dp)
            .verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            TextButton(onClick = onBack) { Text("< Back") }
            Text("Photo backup", style = MaterialTheme.typography.headlineSmall)
        }

        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text("Back up photos", style = MaterialTheme.typography.titleMedium)
                    Switch(
                        checked = vm.backupEnabled,
                        onCheckedChange = {
                            if (it) onRequestPermissions()
                            vm.updateBackupEnabled(it)
                        },
                    )
                }
                Text(
                    "Android decides when background work runs. Expect new photos within the hour, not within seconds — use Back up now when you want them straight away.",
                    style = MaterialTheme.typography.bodySmall,
                )

                HorizontalDivider()

                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text("Into space")
                    Box {
                        TextButton(onClick = { pickingSpace = true }) {
                            Text(prefs.backupSpaceName.ifEmpty { "Choose…" })
                        }
                        DropdownMenu(expanded = pickingSpace, onDismissRequest = { pickingSpace = false }) {
                            vm.spaces.forEach { s ->
                                DropdownMenuItem(
                                    text = { Text(s.name) },
                                    onClick = {
                                        vm.setBackupSpace(s)
                                        pickingSpace = false
                                    },
                                )
                            }
                        }
                    }
                }

                OutlinedTextField(
                    value = folder,
                    onValueChange = { folder = it; vm.setBackupFolder(it) },
                    label = { Text("Subfolder") },
                    placeholder = { Text("Camera") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                Text(
                    "Where backed-up photos land inside the space, e.g. \"Camera\" or \"Camera-${android.os.Build.MODEL}\" if more than one device backs up here. Leave blank for the default.",
                    style = MaterialTheme.typography.bodySmall,
                )

                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text("Only on wi-fi")
                    Switch(checked = wifiOnly, onCheckedChange = { wifiOnly = it; vm.setWifiOnly(it) })
                }
                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text("Include videos")
                    Switch(checked = video, onCheckedChange = { video = it; vm.setIncludeVideo(it) })
                }

                HorizontalDivider()
                Text(
                    prefs.lastRun.ifEmpty { "No backup has run yet." },
                    style = MaterialTheme.typography.bodyMedium,
                )
                Text(
                    "${vm.uploadedCount} item${if (vm.uploadedCount == 1) "" else "s"} backed up from this device.",
                    style = MaterialTheme.typography.bodySmall,
                )
                OutlinedButton(
                    onClick = { onRequestPermissions(); vm.backUpNow() },
                    enabled = vm.backupEnabled && prefs.backupSpaceId.isNotEmpty(),
                ) { Text("Back up now") }
            }
        }

        if (vm.busy) CircularProgressIndicator()
        vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
    }
}

@Composable
fun BrowseScreen(vm: AppViewModel, space: Space, path: String, thumbs: ThumbLoader, onUpload: () -> Unit) {
    val context = LocalContext.current
    var actionEntry by remember { mutableStateOf<Entry?>(null) }
    var action by remember { mutableStateOf("") }

    vm.openRequest?.let { request ->
        LaunchedEffect(request.uri) {
            try {
                val intent = Intent(Intent.ACTION_VIEW)
                    .setDataAndType(request.uri, request.mimeType)
                    .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                context.startActivity(Intent.createChooser(intent, "Open file"))
            } catch (_: Exception) {
                vm.reportError("No installed app can open this file")
            } finally {
                vm.consumeOpenRequest()
            }
        }
    }
    vm.shareUrl?.let { url ->
        LaunchedEffect(url) {
            try {
                context.startActivity(Intent.createChooser(Intent(Intent.ACTION_SEND)
                    .setType("text/plain")
                    .putExtra(Intent.EXTRA_TEXT, url), "Share link"))
            } finally {
                vm.consumeShareUrl()
            }
        }
    }

    Box(Modifier.fillMaxSize()) {
        Column(Modifier.fillMaxSize()) {
            Column(Modifier.padding(horizontal = 16.dp, vertical = 12.dp)) {
                Text(space.name, style = MaterialTheme.typography.titleMedium)
                Text(
                    if (path.isEmpty()) "Space root" else path,
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            HorizontalDivider()
            if (vm.busy) CircularProgressIndicator(Modifier.padding(16.dp))
            vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(16.dp)) }
            vm.notice?.let { Text(it, Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall) }

            LazyColumn(Modifier.fillMaxSize()) {
                items(vm.entries, key = { it.path }) { entry ->
                    EntryRow(
                        entry, space, thumbs,
                        onOpen = { if (entry.isDir) vm.open(space, entry.path) else vm.openFile(space, entry) },
                        onDownload = { vm.download(space, entry) },
                        onRename = { actionEntry = entry; action = "rename" },
                        onMove = { actionEntry = entry; action = "move" },
                        onShare = { vm.share(space, entry) },
                        onDelete = { actionEntry = entry; action = "delete" },
                    )
                }
                if (vm.entries.isEmpty() && !vm.busy) {
                    item {
                        Text("Empty folder.", Modifier.padding(16.dp), style = MaterialTheme.typography.bodySmall)
                    }
                }
            }
        }

        FloatingActionButton(
            onClick = onUpload,
            modifier = Modifier
                .align(Alignment.BottomEnd)
                .padding(20.dp),
        ) { Icon(Icons.Outlined.CloudUpload, contentDescription = "Upload file") }
    }

    val entry = actionEntry
    when (action) {
        "rename" -> entry?.let {
            NameDialog("Rename ${it.name}", it.name, "New name", onDismiss = { action = "" }) { name ->
                vm.rename(space, it, name)
                action = ""
            }
        }
        "move" -> entry?.let {
            NameDialog("Move ${it.name}", path, "Destination folder", onDismiss = { action = "" }) { folder ->
                vm.move(space, it, folder)
                action = ""
            }
        }
        "delete" -> entry?.let {
            AlertDialog(
                onDismissRequest = { action = "" },
                title = { Text("Move to trash?") },
                text = { Text("${it.name} will be removed from this space and can be restored from trash.") },
                confirmButton = { TextButton(onClick = { vm.delete(space, it); action = "" }) { Text("Move to trash") } },
                dismissButton = { TextButton(onClick = { action = "" }) { Text("Cancel") } },
            )
        }
    }
}

@Composable
private fun EntryRow(
    entry: Entry,
    space: Space,
    thumbs: ThumbLoader,
    onOpen: () -> Unit,
    onDownload: () -> Unit,
    onRename: () -> Unit,
    onMove: () -> Unit,
    onShare: () -> Unit,
    onDelete: () -> Unit,
) {
    var menu by remember { mutableStateOf(false) }
    Row(
        Modifier
            .fillMaxWidth()
            .clickable(onClick = onOpen)
            .padding(12.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Box(
            Modifier
                .size(48.dp)
                .background(MaterialTheme.colorScheme.surfaceVariant),
            contentAlignment = Alignment.Center,
        ) {
            if (entry.isDir) {
                Icon(
                    Icons.Outlined.Folder,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.size(28.dp),
                )
            } else {
                val image: ImageBitmap? by produceState<ImageBitmap?>(null, entry.path) {
                    value = if (entry.hasThumbnail) thumbs.load(space.id, entry.path, 128) else null
                }
                val bitmap = image
                if (bitmap != null) {
                    Image(bitmap, entry.name, Modifier.fillMaxSize(), contentScale = ContentScale.Crop)
                } else {
                    Icon(Icons.AutoMirrored.Outlined.InsertDriveFile, contentDescription = null)
                }
            }
        }
        Column(Modifier.weight(1f)) {
            Text(entry.name, style = MaterialTheme.typography.bodyLarge)
            if (!entry.isDir) {
                Text(humanSize(entry.size), style = MaterialTheme.typography.bodySmall)
            }
        }
        Box {
            IconButton(onClick = { menu = true }) {
                Icon(Icons.Outlined.MoreVert, contentDescription = "Actions for ${entry.name}")
            }
            DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                if (!entry.isDir) DropdownMenuItem(text = { Text("Open") }, onClick = { menu = false; onOpen() })
                if (!entry.isDir) DropdownMenuItem(text = { Text("Save to Downloads") }, onClick = { menu = false; onDownload() })
                DropdownMenuItem(text = { Text("Rename") }, onClick = { menu = false; onRename() })
                DropdownMenuItem(text = { Text("Move") }, onClick = { menu = false; onMove() })
                DropdownMenuItem(text = { Text("Share link") }, onClick = { menu = false; onShare() })
                DropdownMenuItem(text = { Text("Move to trash") }, onClick = { menu = false; onDelete() })
            }
        }
    }
}

@Composable
private fun NameDialog(title: String, initial: String, label: String, onDismiss: () -> Unit, onConfirm: (String) -> Unit) {
    var value by remember(title, initial) { mutableStateOf(initial) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = { OutlinedTextField(value = value, onValueChange = { value = it }, label = { Text(label) }, singleLine = true) },
        confirmButton = { TextButton(onClick = { onConfirm(value) }, enabled = value.trim().isNotEmpty()) { Text("Save") } },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

private fun humanSize(bytes: Long): String {
    if (bytes < 1024) return "$bytes B"
    val units = listOf("KB", "MB", "GB", "TB")
    var value = bytes.toDouble() / 1024
    var i = 0
    while (value >= 1024 && i < units.size - 1) {
        value /= 1024
        i++
    }
    return String.format("%.1f %s", value, units[i])
}
