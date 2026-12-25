package app.fileyard.ui

import android.content.Intent
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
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
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Check
import androidx.compose.material.icons.outlined.CloudUpload
import androidx.compose.material.icons.outlined.CreateNewFolder
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.Description
import androidx.compose.material.icons.automirrored.outlined.NoteAdd
import androidx.compose.material.icons.outlined.DriveFolderUpload
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.History
import androidx.compose.material.icons.automirrored.outlined.InsertDriveFile
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.automirrored.outlined.Sort
import androidx.compose.material.icons.outlined.Download
import androidx.compose.material.icons.outlined.Menu
import androidx.compose.material.icons.outlined.MoreVert
import androidx.compose.material.icons.outlined.People
import androidx.compose.material.icons.outlined.Refresh
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material.icons.outlined.Settings
import androidx.compose.material.icons.outlined.UploadFile
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DrawerValue
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.ModalDrawerSheet
import androidx.compose.material3.ModalNavigationDrawer
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberDrawerState
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.LifecycleResumeEffect
import kotlinx.coroutines.launch
import java.time.ZoneId
import app.fileyard.SortBy
import app.fileyard.backup.BackupLayout
import app.fileyard.backup.BackupStatus
import app.fileyard.backup.DateFolders
import app.fileyard.net.Entry
import app.fileyard.net.Space
import app.fileyard.sync.Resolution
import app.fileyard.sync.SyncConflict
import app.fileyard.sync.ConflictKind

@Composable
fun SignInScreen(vm: AppViewModel) {
    var url by remember { mutableStateOf(vm.prefs.serverUrl) }
    var email by remember { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var code by remember { mutableStateOf("") }
    val needsCode = vm.challenge != null

    // On every return to the app, since the phone may have joined the Wi-Fi meanwhile.
    LifecycleResumeEffect(Unit) {
        vm.discoverServer()
        onPauseOrDispose { }
    }

    // Outside the Scaffold, so nothing else keeps it clear of the system bars.
    Column(
        Modifier
            .fillMaxSize()
            .safeDrawingPadding()
            .padding(24.dp)
            .verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text("FileYard", style = MaterialTheme.typography.headlineMedium)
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
                supportingText = { Text("Or your domain, if it has a FileYard DNS record") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                modifier = Modifier.fillMaxWidth(),
            )
            vm.foundServer?.takeIf { it.url != url.trim().trimEnd('/') }?.let { found ->
                Card(Modifier.fillMaxWidth().semantics { liveRegion = LiveRegionMode.Polite }) {
                    Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text("Server found for ${found.domain}", style = MaterialTheme.typography.labelMedium)
                        Text(found.url, style = MaterialTheme.typography.titleMedium)
                        Text("Use it only if you recognize this address.", style = MaterialTheme.typography.bodySmall)
                        OutlinedButton(onClick = { url = found.url; vm.error = null }, enabled = !vm.busy) { Text("Use this address") }
                    }
                }
            }
            if (vm.passwordForm) {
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
                TextButton(onClick = { vm.passwordForm = false }, enabled = !vm.busy) {
                    Text("Sign in with the browser instead")
                }
            } else {
                Button(
                    onClick = { vm.signInWithBrowser(url) },
                    enabled = !vm.busy && url.isNotBlank(),
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Continue in browser") }
                TextButton(onClick = { vm.passwordForm = true }, enabled = !vm.busy) {
                    Text("Sign in here with a password")
                }
            }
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

/**
 * The moment before the first space is known -- either right after sign-in,
 * or when spaces failed to load and there is nothing to browse into yet. The
 * design has no separate space-picker screen; [AppViewModel.refresh] lands in
 * [BrowseScreen] as soon as a space exists, so this is a spinner, not a home.
 */
@Composable
fun HomeScreen(vm: AppViewModel) {
    Column(
        Modifier.fillMaxSize().padding(20.dp),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        if (vm.busy) CircularProgressIndicator()
        vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(top = 12.dp)) }
        if (!vm.busy) {
            OutlinedButton(onClick = { vm.refresh() }, modifier = Modifier.padding(top = 12.dp)) {
                Icon(Icons.Outlined.Refresh, contentDescription = null)
                Text(" Retry")
            }
            // Without this a wrong address, a revoked token or an unreachable
            // server is a dead end: Retry repeats the same failing request.
            TextButton(onClick = { vm.signOut() }, modifier = Modifier.padding(top = 4.dp)) {
                Text("Change server or sign out")
            }
        }
    }
}

@Composable
private fun StorageUsage(storage: app.fileyard.net.StorageSummary) {
    val quota = storage.quotaBytes > 0
    val used = storage.usageBytes
    val total = if (quota) storage.quotaBytes else storage.usageBytes + storage.freeBytes
    if (total <= 0) return
    val progress = (used.toFloat() / total.toFloat()).coerceIn(0f, 1f)
    Column(Modifier.padding(top = 8.dp), verticalArrangement = Arrangement.spacedBy(3.dp)) {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
            Text("Your storage", style = MaterialTheme.typography.labelSmall)
            Text("${(progress * 100).toInt()}%", style = MaterialTheme.typography.labelSmall)
        }
        LinearProgressIndicator(progress = { progress }, modifier = Modifier.fillMaxWidth())
        Text("${humanSize(used)} of ${humanSize(total)} used", style = MaterialTheme.typography.bodySmall)
        Text("${humanSize(storage.liveBytes)} files · ${humanSize(storage.trashBytes)} trash · ${humanSize(storage.versionBytes)} versions", style = MaterialTheme.typography.bodySmall)
        if (!quota) Text("${humanSize(storage.freeBytes)} can still be stored here", style = MaterialTheme.typography.bodySmall)
    }
}

@Composable
fun SettingsScreen(vm: AppViewModel, onRequestPermissions: () -> Unit, onBack: () -> Unit) {
    val prefs = vm.prefs
    var wifiOnly by remember { mutableStateOf(prefs.wifiOnly) }
    var video by remember { mutableStateOf(prefs.includeVideo) }
    var folder by remember { mutableStateOf(prefs.backupFolder) }
    var pickingSpace by remember { mutableStateOf(false) }
    var choosingFolders by remember { mutableStateOf(false) }
    LaunchedEffect(Unit) { vm.loadDeviceFolders() }
    // Also after the photo permission was answered, which pauses the app.
    LifecycleResumeEffect(Unit) {
        vm.loadBackupCoverage()
        onPauseOrDispose { }
    }

    if (choosingFolders) {
        FolderChooser(
            folders = vm.deviceFolders,
            chosen = vm.backupFolders,
            onDismiss = { choosingFolders = false },
            onSave = { vm.chooseBackupFolders(it); choosingFolders = false },
        )
    }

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
                BackupLayoutSettings(vm, folder)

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
                Row(
                    Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Column(Modifier.weight(1f)) {
                        Text("Device folders")
                        Text(
                            folderSummary(vm.backupFolders, vm.deviceFolders),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    TextButton(onClick = { onRequestPermissions(); vm.loadDeviceFolders(); choosingFolders = true }) {
                        Text("Choose")
                    }
                }

                HorizontalDivider()
                BackupState(vm, wifiOnly)
                OutlinedButton(
                    onClick = { onRequestPermissions(); vm.backUpNow() },
                    enabled = vm.backupEnabled && prefs.backupSpaceId.isNotEmpty() && vm.backupStatus == null,
                ) { Text("Back up now") }
            }
        }

        if (vm.busy) CircularProgressIndicator()
        vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
    }
}

/** How files are arranged on the server, and the offer to move the ones arranged another way. */
@Composable
private fun BackupLayoutSettings(vm: AppViewModel, root: String) {
    val layout = vm.backupLayout
    var choosingDates by remember { mutableStateOf(false) }
    var confirming by remember { mutableStateOf(false) }
    Row(
        Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text("Keep the phone's folders", Modifier.weight(1f))
        Switch(checked = layout.phoneFolders, onCheckedChange = { vm.updateBackupLayout(layout.copy(phoneFolders = it)) })
    }
    Row(
        Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text("Date folders")
        Box {
            TextButton(onClick = { choosingDates = true }) { Text(layout.dates.label) }
            DropdownMenu(expanded = choosingDates, onDismissRequest = { choosingDates = false }) {
                DateFolders.entries.forEach { dates ->
                    DropdownMenuItem(
                        text = { Text(dates.label) },
                        onClick = {
                            vm.updateBackupLayout(layout.copy(dates = dates))
                            choosingDates = false
                        },
                    )
                }
            }
        }
    }
    val example = layout.folder(root, "Pictures/Telegram/", System.currentTimeMillis(), ZoneId.systemDefault())
    Text("A photo from Pictures/Telegram taken today goes to $example", style = MaterialTheme.typography.bodySmall)

    val count = vm.misplacedBackups
    if (count > 0 && vm.backupEnabled && vm.backupStatus == null) {
        val files = if (count == 1) "1 file" else "$count files"
        Text("$files already on the server ${if (count == 1) "is" else "are"} arranged another way.", style = MaterialTheme.typography.bodySmall)
        OutlinedButton(onClick = { confirming = true }) { Text("Move to the new folders") }
        if (confirming) {
            AlertDialog(
                onDismissRequest = { confirming = false },
                title = { Text("Move $files?") },
                text = {
                    Text(
                        "The server moves them in ${vm.prefs.backupSpaceName}, without uploading anything again. Folders left empty go to the trash.\n\n" +
                            "Share links to single files that move stop working.\n\n" +
                            "Files that are no longer on this phone stay where they are.",
                    )
                },
                confirmButton = { TextButton(onClick = { confirming = false; vm.rearrangeBackups() }) { Text("Move") } },
                dismissButton = { TextButton(onClick = { confirming = false }) { Text("Cancel") } },
            )
        }
    }
}

/** What the backup is doing now, or how the last one ended, and how much of the phone is covered. */
@Composable
private fun BackupState(vm: AppViewModel, wifiOnly: Boolean) {
    val status = vm.backupStatus
    Text(
        when (status) {
            null -> vm.lastBackup.ifEmpty { "No backup has run yet." }
            BackupStatus.Waiting -> if (wifiOnly) "Waiting for Wi-Fi" else "Waiting for a connection"
            BackupStatus.Looking -> "Looking for new photos"
            is BackupStatus.Moving -> "Moving file ${status.current} of ${status.total} on the server"
            is BackupStatus.Sending -> "Backing up ${status.current} of ${status.total}"
        },
        style = MaterialTheme.typography.bodyMedium,
    )
    when (status) {
        BackupStatus.Looking -> LinearProgressIndicator(Modifier.fillMaxWidth())
        is BackupStatus.Moving -> LinearProgressIndicator(
            progress = { (status.current - 1).toFloat() / status.total },
            modifier = Modifier.fillMaxWidth(),
        )
        is BackupStatus.Sending -> {
            LinearProgressIndicator(
                progress = { (status.current - 1).toFloat() / status.total },
                modifier = Modifier.fillMaxWidth(),
            )
            Text(status.name, style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        else -> Unit
    }
    ((status as? BackupStatus.Sending)?.coverage ?: vm.backupCoverage)?.let {
        Text(
            "${it.backedUp} of ${it.onPhone} ${if (vm.prefs.includeVideo) "photos and videos" else "photos"} in the chosen folders backed up",
            style = MaterialTheme.typography.bodySmall,
        )
    }
}

private fun folderSummary(chosen: Set<String>?, folders: List<app.fileyard.backup.DeviceFolder>?): String {
    if (chosen == null) return "Every folder with photos or videos"
    val names = folders.orEmpty().filter { it.id in chosen }.map { it.name }
    return when {
        names.isEmpty() -> "None of the folders on this device"
        names.size <= 3 -> names.joinToString(", ")
        else -> names.take(2).joinToString(", ") + " and ${names.size - 2} more"
    }
}

@Composable
private fun FolderChooser(
    folders: List<app.fileyard.backup.DeviceFolder>?,
    chosen: Set<String>?,
    onDismiss: () -> Unit,
    onSave: (Set<String>) -> Unit,
) {
    // Seeded once the list arrives, so "every folder" shows as every box ticked.
    var selection by remember(folders) {
        mutableStateOf(chosen ?: folders.orEmpty().map { it.id }.toSet())
    }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Folders to back up") },
        text = {
            when {
                folders == null -> CircularProgressIndicator()
                folders.isEmpty() -> Text("No photos or videos found. If you have not allowed access to photos, allow it and try again.")
                else -> Column {
                    Text(
                        "Folders you leave unticked, and folders created later, are not backed up. Already uploaded files stay on the server.",
                        style = MaterialTheme.typography.bodySmall,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        TextButton(onClick = { selection = folders.map { it.id }.toSet() }) { Text("All") }
                        TextButton(onClick = { selection = emptySet() }) { Text("None") }
                    }
                    LazyColumn(Modifier.heightIn(max = 360.dp)) {
                        items(folders, key = { it.id }) { f ->
                            Row(
                                Modifier
                                    .fillMaxWidth()
                                    .clickable { selection = if (f.id in selection) selection - f.id else selection + f.id },
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                Checkbox(checked = f.id in selection, onCheckedChange = null, modifier = Modifier.padding(8.dp))
                                Column(Modifier.weight(1f)) {
                                    Text(f.name, style = MaterialTheme.typography.bodyLarge)
                                    Text(
                                        "${f.path.ifEmpty { "/" }} · ${f.count}",
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        },
        confirmButton = {
            // An empty choice would leave backup on and doing nothing; turning
            // it off is the honest way to get that.
            TextButton(onClick = { onSave(selection) }, enabled = !folders.isNullOrEmpty() && selection.isNotEmpty()) {
                Text("Save")
            }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text("Cancel") } },
    )
}

@Composable
fun SyncScreen(vm: AppViewModel, onChooseVault: () -> Unit) {
    var selectedConflict by remember { mutableStateOf<SyncConflict?>(null) }
    var removeMount by remember { mutableStateOf<app.fileyard.sync.SyncMount?>(null) }
    val pending = vm.selectedVaultUri

    Column(
        Modifier.fillMaxSize().padding(20.dp).verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Text("Folder sync", style = MaterialTheme.typography.headlineSmall)
        Text(
            "Keep an entire local folder, including an Obsidian vault's settings and attachments, synchronized in both directions.",
            style = MaterialTheme.typography.bodySmall,
        )
        if (vm.obsidianInstalled && pending == null) {
            Card(Modifier.fillMaxWidth().clickable(onClick = onChooseVault)) {
                Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text("Obsidian detected", style = MaterialTheme.typography.titleMedium)
                    Text("Select a vault to keep it synchronized with FileYard.", style = MaterialTheme.typography.bodySmall)
                }
            }
        }

        if (pending != null) {
            AddSyncMountCard(vm)
        } else {
            Button(onClick = onChooseVault, modifier = Modifier.fillMaxWidth()) { Text("Add sync folder") }
        }

        if (vm.syncConflicts.isNotEmpty()) {
            Text("Needs your decision", style = MaterialTheme.typography.titleMedium, color = MaterialTheme.colorScheme.error)
            vm.syncConflicts.forEach { conflict ->
                val mount = vm.syncMounts.firstOrNull { it.id == conflict.mountId }
                Card(Modifier.fillMaxWidth().clickable { selectedConflict = conflict; vm.loadConflictComparison(conflict) }) {
                    Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text(conflict.path, style = MaterialTheme.typography.titleSmall)
                        Text("${mount?.name.orEmpty()} · Both copies are preserved", style = MaterialTheme.typography.bodySmall)
                        Text("Review conflict", color = MaterialTheme.colorScheme.primary)
                    }
                }
            }
        }

        Text("Synchronized folders", style = MaterialTheme.typography.titleMedium)
        vm.syncMounts.forEach { mount ->
            Card(Modifier.fillMaxWidth()) {
                Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(mount.name, style = MaterialTheme.typography.titleSmall)
                            Text("${mount.spaceName} / ${mount.remoteRoot}", style = MaterialTheme.typography.bodySmall)
                        }
                        Switch(mount.enabled, onCheckedChange = { vm.setSyncEnabled(mount, it) })
                    }
                    Text(mount.lastRun.ifEmpty { "Not synchronized yet" }, style = MaterialTheme.typography.bodySmall)
                    if (mount.state == "running") {
                        LinearProgressIndicator(Modifier.fillMaxWidth())
                        Text("${mount.progressDone} checked${mount.currentPath.takeIf(String::isNotEmpty)?.let { " · $it" }.orEmpty()}", style = MaterialTheme.typography.bodySmall)
                    }
                    if (mount.lastError.isNotEmpty()) {
                        Text(mount.lastError, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                        TextButton(onClick = { vm.retrySync(mount) }) { Text("Retry this folder") }
                    }
                    TextButton(onClick = { removeMount = mount }) { Text("Remove sync") }
                }
            }
        }
        OutlinedButton(onClick = vm::syncNow, enabled = vm.syncMounts.any { it.enabled }) { Text("Sync now") }
        Text("Android schedules background sync opportunistically. Sync now requests an immediate run.", style = MaterialTheme.typography.bodySmall)
        if (vm.busy) CircularProgressIndicator()
        vm.notice?.let { Text(it, style = MaterialTheme.typography.bodySmall, modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite }) }
        vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.semantics { liveRegion = LiveRegionMode.Assertive }) }
    }

    selectedConflict?.let { conflict ->
        ConflictDialog(conflict, vm.conflictComparison, onDismiss = { selectedConflict = null; vm.clearConflictComparison() }) { resolution, name ->
            vm.resolveConflict(conflict, resolution, name)
            selectedConflict = null
        }
    }
    removeMount?.let { mount ->
        AlertDialog(
            onDismissRequest = { removeMount = null }, title = { Text("Remove folder sync?") },
            text = { Text("Files on the phone and server will remain. FileYard will forget their sync history.") },
            confirmButton = { TextButton(onClick = { vm.removeSyncMount(mount); removeMount = null }) { Text("Remove") } },
            dismissButton = { TextButton(onClick = { removeMount = null }) { Text("Cancel") } },
        )
    }
}

@Composable
private fun AddSyncMountCard(vm: AppViewModel) {
    var name by remember { mutableStateOf("Obsidian vault") }
    var folder by remember { mutableStateOf("Obsidian") }
    var selectedSpace by remember(vm.spaces) { mutableStateOf(vm.spaces.firstOrNull { it.isPersonal } ?: vm.spaces.firstOrNull()) }
    var spacesOpen by remember { mutableStateOf(false) }
    var createSpace by remember { mutableStateOf(false) }
    var newSpaceName by remember { mutableStateOf("Obsidian") }
    Card(Modifier.fillMaxWidth()) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text("Configure folder", style = MaterialTheme.typography.titleMedium)
            OutlinedTextField(name, { name = it }, label = { Text("Name") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
                Text("Create a separate space")
                Switch(createSpace, onCheckedChange = {
                    createSpace = it
                    folder = if (it) "" else folder.ifEmpty { "Obsidian" }
                })
            }
            if (createSpace) {
                OutlinedTextField(newSpaceName, { newSpaceName = it }, label = { Text("New space name") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            } else {
                Box {
                    OutlinedButton(onClick = { spacesOpen = true }) { Text(selectedSpace?.name ?: "Choose a space") }
                    DropdownMenu(spacesOpen, { spacesOpen = false }) {
                        vm.spaces.forEach { space -> DropdownMenuItem(text = { Text(space.name) }, onClick = { selectedSpace = space; spacesOpen = false }) }
                    }
                }
            }
            OutlinedTextField(folder, { folder = it }, label = { Text("Folder in space") }, placeholder = { Text("Notes/My vault") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            Text("All files and subfolders will sync. Select the vault root, not an individual notes folder.", style = MaterialTheme.typography.bodySmall)
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Button(
                    onClick = { vm.addSyncMount(name, selectedSpace, folder, if (createSpace) newSpaceName else "") },
                    enabled = name.isNotBlank() && ((createSpace && newSpaceName.isNotBlank()) || (!createSpace && selectedSpace != null)),
                ) { Text("Start syncing") }
                TextButton(onClick = vm::cancelSelectedVault) { Text("Cancel") }
            }
        }
    }
}

@Composable
private fun ConflictDialog(conflict: SyncConflict, comparison: ConflictComparison?, onDismiss: () -> Unit, resolve: (Resolution, String) -> Unit) {
    var renameMode by remember { mutableStateOf<Resolution?>(null) }
    var rename by remember(conflict.path) { mutableStateOf(conflict.path.substringBeforeLast('/', "").let { p -> if (p.isEmpty()) "copy-${conflict.path}" else "$p/copy-${conflict.path.substringAfterLast('/')}" }) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Resolve sync conflict") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(conflict.path)
                Text("FileYard stopped syncing this file before replacing either copy. Choose which version should become canonical.", style = MaterialTheme.typography.bodySmall)
                comparison?.let {
                    Text(it.note, style = MaterialTheme.typography.bodySmall)
                    it.local?.let { body -> Text("Phone copy", style = MaterialTheme.typography.labelLarge); Text(body, style = MaterialTheme.typography.bodySmall, maxLines = 10) }
                    it.remote?.let { body -> Text("Server copy", style = MaterialTheme.typography.labelLarge); Text(body, style = MaterialTheme.typography.bodySmall, maxLines = 10) }
                }
                if (conflict.kind == ConflictKind.BOTH_CHANGED || conflict.kind == ConflictKind.BOTH_EXIST) {
                    Button(onClick = { resolve(Resolution.KEEP_BOTH, "") }, modifier = Modifier.fillMaxWidth()) { Text("Keep both") }
                }
                OutlinedButton(onClick = { resolve(Resolution.KEEP_LOCAL, "") }, modifier = Modifier.fillMaxWidth()) { Text("Keep phone copy") }
                OutlinedButton(onClick = { resolve(Resolution.KEEP_REMOTE, "") }, modifier = Modifier.fillMaxWidth()) { Text("Keep server copy") }
                if (conflict.kind == ConflictKind.BOTH_CHANGED || conflict.kind == ConflictKind.BOTH_EXIST) {
                    TextButton(onClick = { renameMode = Resolution.RENAME_LOCAL }) { Text("Rename phone copy…") }
                    TextButton(onClick = { renameMode = Resolution.RENAME_REMOTE }) { Text("Rename server copy…") }
                }
                renameMode?.let {
                    OutlinedTextField(rename, { rename = it }, label = { Text("New relative path") }, modifier = Modifier.fillMaxWidth())
                    Button(onClick = { resolve(it, rename) }, enabled = rename.isNotBlank()) { Text("Rename and resolve") }
                }
            }
        },
        confirmButton = { TextButton(onClick = onDismiss) { Text("Skip for now") } },
    )
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun BrowseScreen(
    vm: AppViewModel,
    space: Space,
    path: String,
    thumbs: ThumbLoader,
    onUploadFiles: () -> Unit,
    onUploadFolder: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val drawerState = rememberDrawerState(DrawerValue.Closed)

    var actionEntry by remember { mutableStateOf<Entry?>(null) }
    var action by remember { mutableStateOf("") }
    var searchOpen by remember { mutableStateOf(false) }
    var accountMenuOpen by remember { mutableStateOf(false) }
    var fabOpen by remember { mutableStateOf(false) }
    var newFolderActive by remember { mutableStateOf(false) }
    var newFolderName by remember { mutableStateOf("") }
    var newFileExtension by remember { mutableStateOf<String?>(null) }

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
    // Back from the note editor: the note may have been saved, so its size
    // and date in this listing are stale.
    val noteEditor = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) {
        vm.open(space, path)
    }
    vm.noteRequest?.let { request ->
        LaunchedEffect(request) {
            noteEditor.launch(app.fileyard.notes.NoteActivity.intent(
                context, request.space.id, request.entry.path, request.entry.name,
                request.entry.size, request.entry.etag, canEdit = request.space.role != "viewer",
            ))
            vm.consumeNoteRequest()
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

    ModalNavigationDrawer(
        drawerState = drawerState,
        drawerContent = {
            ModalDrawerSheet {
                FilesDrawer(vm, currentSpaceId = space.id) {
                    scope.launch { drawerState.close() }
                }
            }
        },
    ) {
        Box(Modifier.fillMaxSize()) {
            Column(Modifier.fillMaxSize()) {
                if (vm.selected.isNotEmpty()) {
                    SelectionBar(
                        count = vm.selected.size,
                        onClear = vm::clearSelection,
                        onDownload = { vm.bulkDownload(space) },
                        onDelete = { vm.bulkDelete(space, path) },
                    )
                } else {
                    BrowseTopBar(
                        title = if (path.isEmpty()) space.name else path.substringAfterLast('/'),
                        searchOpen = searchOpen,
                        query = vm.searchQuery,
                        onQueryChange = vm::search,
                        onOpenSearch = { searchOpen = true },
                        onCloseSearch = { searchOpen = false; vm.search("") },
                        onOpenDrawer = { scope.launch { drawerState.open() } },
                        initials = initialsOf(vm.prefs.username),
                        onAvatarClick = { accountMenuOpen = true },
                        accountMenuOpen = accountMenuOpen,
                        onDismissAccountMenu = { accountMenuOpen = false },
                        onSignOut = { accountMenuOpen = false; vm.signOut() },
                        sortBy = vm.sortBy,
                        sortDescending = vm.sortDescending,
                        onSort = vm::sort,
                        onSnapshots = if (space.snapshots) ({ vm.openSnapshotSpace(space, path) }) else null,
                    )
                }

                if (path.isNotEmpty()) Breadcrumb(space, path, onNavigate = { p -> vm.open(space, p) })

                if (vm.busy) CircularProgressIndicator(Modifier.padding(16.dp))
                vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(16.dp)) }
                vm.notice?.let { Text(it, Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall) }

                val visible = vm.visibleEntries
                androidx.compose.material3.pulltorefresh.PullToRefreshBox(
                    isRefreshing = vm.refreshing,
                    onRefresh = { vm.reload(space, path) },
                    modifier = Modifier.fillMaxSize(),
                ) {
                    LazyColumn(Modifier.fillMaxSize()) {
                        items(visible, key = { it.path }) { entry ->
                            EntryRow(
                                entry, space, thumbs,
                                selected = entry.path in vm.selected,
                                onToggleSelect = { vm.toggleSelect(entry.path) },
                                onOpen = { if (entry.isDir) vm.open(space, entry.path) else vm.openFile(space, entry) },
                                onDownload = { vm.download(space, entry) },
                                onRename = { actionEntry = entry; action = "rename" },
                                onMove = { actionEntry = entry; action = "move" },
                                onShare = { vm.share(space, entry) },
                                onDelete = { actionEntry = entry; action = "delete" },
                            )
                        }
                        if (visible.isEmpty() && !vm.busy) {
                            item {
                                Text(
                                    if (vm.searchQuery.isNotBlank()) "No files match \"${vm.searchQuery}\"" else "This folder is empty",
                                    Modifier.padding(24.dp),
                                    style = MaterialTheme.typography.bodySmall,
                                )
                            }
                        }
                    }
                }
            }

            UploadToasts(
                vm.uploads,
                vm.downloads,
                onCancelDownload = { vm.cancelDownload(it) },
                modifier = Modifier.align(Alignment.BottomCenter).padding(bottom = 88.dp),
            )

            FloatingActionButton(
                onClick = { fabOpen = true },
                modifier = Modifier.align(Alignment.BottomEnd).padding(20.dp),
            ) { Icon(Icons.Outlined.CloudUpload, contentDescription = "Add files") }
        }
    }

    if (fabOpen) {
        val sheetState = rememberModalBottomSheetState()
        ModalBottomSheet(onDismissRequest = { fabOpen = false }, sheetState = sheetState) {
            Column {
                SheetAction(Icons.Outlined.UploadFile, "Upload files") { fabOpen = false; onUploadFiles() }
                SheetAction(Icons.Outlined.DriveFolderUpload, "Upload folder") { fabOpen = false; onUploadFolder() }
                SheetAction(Icons.Outlined.CreateNewFolder, "New folder") { fabOpen = false; newFolderName = ""; newFolderActive = true }
                if (space.role != "viewer") {
                    SheetAction(Icons.AutoMirrored.Outlined.NoteAdd, "New note") { fabOpen = false; newFileExtension = ".md" }
                    SheetAction(Icons.Outlined.Description, "New text file") { fabOpen = false; newFileExtension = ".txt" }
                }
            }
        }
    }

    if (newFolderActive) {
        NameDialog("New folder", "", "Folder name", onDismiss = { newFolderActive = false }) { name ->
            vm.createFolder(space, path, name)
            newFolderActive = false
        }
    }

    newFileExtension?.let { ext ->
        NameDialog(if (ext == ".md") "New note" else "New text file", "", "Name", onDismiss = { newFileExtension = null }) { name ->
            vm.createTextFile(space, path, name, ext)
            newFileExtension = null
        }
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
private fun BrowseTopBar(
    title: String,
    searchOpen: Boolean,
    query: String,
    onQueryChange: (String) -> Unit,
    onOpenSearch: () -> Unit,
    onCloseSearch: () -> Unit,
    onOpenDrawer: () -> Unit,
    initials: String,
    onAvatarClick: () -> Unit,
    accountMenuOpen: Boolean,
    onDismissAccountMenu: () -> Unit,
    onSignOut: () -> Unit,
    sortBy: SortBy,
    sortDescending: Boolean,
    onSort: (SortBy) -> Unit,
    onSnapshots: (() -> Unit)? = null,
) {
    var sortMenuOpen by remember { mutableStateOf(false) }
    Row(
        Modifier.fillMaxWidth().padding(horizontal = 4.dp, vertical = 6.dp).height(48.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (!searchOpen) {
            IconButton(onClick = onOpenDrawer) { Icon(Icons.Outlined.Menu, contentDescription = "Spaces") }
            Text(
                title,
                style = MaterialTheme.typography.titleLarge,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f).padding(horizontal = 4.dp),
            )
            IconButton(onClick = onOpenSearch) { Icon(Icons.Outlined.Search, contentDescription = "Search this space") }
            if (onSnapshots != null) {
                IconButton(onClick = onSnapshots) {
                    Icon(Icons.Outlined.History, contentDescription = "This folder in earlier snapshots")
                }
            }
            Box {
                IconButton(onClick = { sortMenuOpen = true }) { Icon(Icons.AutoMirrored.Outlined.Sort, contentDescription = "Sort") }
                DropdownMenu(expanded = sortMenuOpen, onDismissRequest = { sortMenuOpen = false }) {
                    listOf(SortBy.NAME to "Name", SortBy.SIZE to "Size", SortBy.MODIFIED to "Modified").forEach { (key, label) ->
                        val current = key == sortBy
                        DropdownMenuItem(
                            text = { Text(if (current) "$label ${if (sortDescending) "↓" else "↑"}" else label) },
                            leadingIcon = {
                                if (current) Icon(Icons.Outlined.Check, contentDescription = null)
                                else Spacer(Modifier.size(24.dp))
                            },
                            onClick = { onSort(key); sortMenuOpen = false },
                        )
                    }
                }
            }
            Box {
                Box(
                    Modifier
                        .size(32.dp)
                        .clip(CircleShape)
                        .background(MaterialTheme.colorScheme.primary)
                        .clickable(onClick = onAvatarClick),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(initials, color = MaterialTheme.colorScheme.onPrimary, style = MaterialTheme.typography.labelSmall, fontWeight = FontWeight.SemiBold)
                }
                DropdownMenu(expanded = accountMenuOpen, onDismissRequest = onDismissAccountMenu) {
                    DropdownMenuItem(text = { Text("Sign out") }, onClick = onSignOut)
                }
            }
        } else {
            IconButton(onClick = onCloseSearch) { Icon(Icons.AutoMirrored.Outlined.ArrowBack, contentDescription = "Close search") }
            OutlinedTextField(
                value = query,
                onValueChange = onQueryChange,
                placeholder = { Text("Search this space") },
                singleLine = true,
                modifier = Modifier.weight(1f),
            )
        }
    }
}

@Composable
private fun SelectionBar(count: Int, onClear: () -> Unit, onDownload: () -> Unit, onDelete: () -> Unit) {
    Row(
        Modifier
            .fillMaxWidth()
            .background(MaterialTheme.colorScheme.primaryContainer)
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        IconButton(onClick = onClear) { Icon(Icons.Outlined.Close, contentDescription = "Clear selection") }
        Text("$count selected", style = MaterialTheme.typography.titleSmall, modifier = Modifier.weight(1f), color = MaterialTheme.colorScheme.onPrimaryContainer)
        IconButton(onClick = onDownload) { Icon(Icons.Outlined.Download, contentDescription = "Download as zip") }
        IconButton(onClick = onDelete) { Icon(Icons.Outlined.Delete, contentDescription = "Move to trash", tint = MaterialTheme.colorScheme.error) }
    }
}

@Composable
private fun Breadcrumb(space: Space, path: String, onNavigate: (String) -> Unit) {
    val parts = path.split('/')
    LazyRow(Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 4.dp), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
        item {
            CrumbChip(space.name) { onNavigate("") }
        }
        var acc = ""
        parts.forEachIndexed { i, part ->
            acc = if (acc.isEmpty()) part else "$acc/$part"
            val target = acc
            val isLast = i == parts.size - 1
            item {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text("/", color = MaterialTheme.colorScheme.outline, modifier = Modifier.padding(horizontal = 2.dp))
                    if (isLast) {
                        Text(part, style = MaterialTheme.typography.labelLarge, fontWeight = FontWeight.SemiBold)
                    } else {
                        CrumbChip(part) { onNavigate(target) }
                    }
                }
            }
        }
    }
}

@Composable
private fun CrumbChip(label: String, onClick: () -> Unit) {
    Text(
        label,
        style = MaterialTheme.typography.labelLarge,
        color = MaterialTheme.colorScheme.primary,
        maxLines = 1,
        overflow = TextOverflow.Ellipsis,
        modifier = Modifier.widthIn(max = 140.dp).clickable(onClick = onClick),
    )
}

@Composable
private fun FilesDrawer(vm: AppViewModel, currentSpaceId: String, onNavigate: () -> Unit) {
    Column(Modifier.fillMaxSize().padding(vertical = 8.dp)) {
        Row(Modifier.padding(horizontal = 20.dp, vertical = 12.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
            Icon(Icons.Outlined.Folder, contentDescription = null, tint = MaterialTheme.colorScheme.primary, modifier = Modifier.size(28.dp))
            Text("Files", style = MaterialTheme.typography.titleLarge)
        }
        Text(
            "SPACES",
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(horizontal = 20.dp, vertical = 4.dp),
        )
        Column(Modifier.verticalScroll(rememberScrollState()).weight(1f)) {
            vm.spaces.forEach { space ->
                val active = space.id == currentSpaceId
                Row(
                    Modifier
                        .fillMaxWidth()
                        .background(if (active) MaterialTheme.colorScheme.primaryContainer else Color.Transparent)
                        .clickable { vm.open(space, ""); onNavigate() }
                        .padding(horizontal = 20.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Icon(
                        if (space.isPersonal) Icons.Outlined.Folder else Icons.Outlined.People,
                        contentDescription = null,
                        tint = if (active) MaterialTheme.colorScheme.onPrimaryContainer else MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.size(20.dp),
                    )
                    Column(Modifier.weight(1f)) {
                        Text(
                            space.name,
                            style = MaterialTheme.typography.bodyLarge,
                            fontWeight = if (active) FontWeight.SemiBold else FontWeight.Normal,
                            color = if (active) MaterialTheme.colorScheme.onPrimaryContainer else MaterialTheme.colorScheme.onSurface,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (!space.isPersonal) {
                            Text(
                                "${space.role.replaceFirstChar { it.uppercase() }} access",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                    }
                }
            }
            if (vm.spaces.any { it.snapshots }) {
                Row(
                    Modifier
                        .fillMaxWidth()
                        .clickable { vm.openSnapshots(); onNavigate() }
                        .padding(horizontal = 20.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Icon(
                        Icons.Outlined.History,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.size(20.dp),
                    )
                    Text("Snapshots", style = MaterialTheme.typography.bodyLarge)
                }
            }
        }
        HorizontalDivider()
        Column(Modifier.padding(20.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            vm.storageSummary?.let { StorageUsage(it) }
            Text(vm.prefs.serverUrl, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Text(
                "Version ${app.fileyard.BuildConfig.VERSION_NAME}",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween, verticalAlignment = Alignment.CenterVertically) {
                Text(vm.prefs.username, style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f))
                TextButton(onClick = { vm.signOut() }) { Text("Sign out") }
            }
        }
    }
}

@Composable
private fun SheetAction(icon: androidx.compose.ui.graphics.vector.ImageVector, label: String, onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().clickable(onClick = onClick).padding(horizontal = 20.dp, vertical = 14.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(16.dp),
    ) {
        Icon(icon, contentDescription = null)
        Text(label, style = MaterialTheme.typography.bodyLarge)
    }
}

@Composable
private fun UploadToasts(
    uploads: List<UploadProgress>,
    downloads: List<DownloadProgress>,
    onCancelDownload: (java.util.UUID) -> Unit,
    modifier: Modifier = Modifier,
) {
    if (uploads.isEmpty() && downloads.isEmpty()) return
    val context = LocalContext.current
    Column(modifier.fillMaxWidth().padding(horizontal = 12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
        downloads.forEach { d ->
            Surface(shape = RoundedCornerShape(10.dp), tonalElevation = 4.dp, modifier = Modifier.fillMaxWidth()) {
                Column(Modifier.padding(start = 10.dp, top = 2.dp, bottom = 10.dp)) {
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                        Icon(Icons.Outlined.Download, contentDescription = null, modifier = Modifier.size(16.dp))
                        Text(
                            d.name,
                            style = MaterialTheme.typography.labelMedium,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f).padding(start = 6.dp),
                        )
                        val size = { n: Long -> android.text.format.Formatter.formatShortFileSize(context, n) }
                        Text(
                            when {
                                d.waiting -> "Waiting"
                                d.total > 0 -> "${d.received * 100 / d.total}%"
                                else -> size(d.received)
                            },
                            style = MaterialTheme.typography.labelSmall,
                        )
                        IconButton(onClick = { onCancelDownload(d.id) }) {
                            Icon(Icons.Outlined.Close, contentDescription = "Cancel download")
                        }
                    }
                    if (d.total > 0 && !d.waiting) {
                        LinearProgressIndicator(
                            progress = { d.received.toFloat() / d.total },
                            modifier = Modifier.fillMaxWidth().padding(end = 10.dp),
                        )
                    } else {
                        LinearProgressIndicator(Modifier.fillMaxWidth().padding(end = 10.dp))
                    }
                }
            }
        }
        uploads.forEach { u ->
            Surface(shape = RoundedCornerShape(10.dp), tonalElevation = 4.dp, modifier = Modifier.fillMaxWidth()) {
                Column(Modifier.padding(10.dp)) {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
                        Text(u.name, style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f, fill = false))
                        Text(if (u.done) "Done" else "${u.progress}%", style = MaterialTheme.typography.labelSmall)
                    }
                    LinearProgressIndicator(progress = { u.progress / 100f }, modifier = Modifier.fillMaxWidth().padding(top = 6.dp))
                }
            }
        }
    }
}

private fun initialsOf(name: String): String {
    val parts = name.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }
    if (parts.isEmpty()) return "?"
    return if (parts.size == 1) parts[0].take(2).uppercase() else (parts[0].take(1) + parts.last().take(1)).uppercase()
}

/** A colored, extension-derived tile for a file with no thumbnail -- mirrors [app.fileyard.backup.Naming]'s sense of what a file "is", but for display only. */
private fun iconFor(name: String): Pair<String, Color> {
    val ext = name.substringAfterLast('.', "").lowercase()
    return when (ext) {
        "pdf" -> "PDF" to Color(0xFFC0392B)
        "doc", "docx" -> "DOC" to Color(0xFF2E5FA3)
        "xlsx", "csv" -> "XLS" to Color(0xFF3E8853)
        "jpg", "jpeg", "png", "heic", "webp" -> "IMG" to Color(0xFF8E4BA8)
        "mp4", "mkv", "mov" -> "VID" to Color(0xFFC23374)
        "zip", "gz", "tar" -> "ZIP" to Color(0xFFB07A22)
        "md", "txt" -> "TXT" to Color(0xFF64748B)
        else -> (ext.take(3).uppercase().ifEmpty { "FILE" }) to Color(0xFF6B7A89)
    }
}

@Composable
private fun EntryRow(
    entry: Entry,
    space: Space,
    thumbs: ThumbLoader,
    selected: Boolean,
    onToggleSelect: () -> Unit,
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
            .background(if (selected) MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.35f) else Color.Transparent)
            .clickable(onClick = onOpen)
            .padding(horizontal = 8.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Checkbox(checked = selected, onCheckedChange = { onToggleSelect() })
        Box(
            Modifier
                .size(44.dp)
                .background(MaterialTheme.colorScheme.surfaceVariant, RoundedCornerShape(8.dp)),
            contentAlignment = Alignment.Center,
        ) {
            if (entry.isDir) {
                Icon(
                    Icons.Outlined.Folder,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.size(26.dp),
                )
            } else {
                val image: ImageBitmap? by produceState<ImageBitmap?>(null, entry.path) {
                    value = if (entry.hasThumbnail) thumbs.load(space.id, entry.path, 128) else null
                }
                val bitmap = image
                if (bitmap != null) {
                    Image(bitmap, entry.name, Modifier.fillMaxSize(), contentScale = ContentScale.Crop)
                } else {
                    val (label, color) = iconFor(entry.name)
                    Box(Modifier.fillMaxSize().background(color, RoundedCornerShape(8.dp)), contentAlignment = Alignment.Center) {
                        Text(label, color = Color.White, style = MaterialTheme.typography.labelSmall, fontWeight = FontWeight.Bold)
                    }
                }
            }
        }
        Column(Modifier.weight(1f)) {
            Text(entry.name, style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                if (entry.isDir) "Folder" else humanSize(entry.size),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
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

internal fun humanSize(bytes: Long): String {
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
