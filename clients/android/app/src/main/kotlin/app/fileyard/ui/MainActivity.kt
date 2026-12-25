package app.fileyard.ui

import android.Manifest
import android.os.Build
import android.os.Bundle
import android.content.Intent
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.asPaddingValues
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.foundation.layout.padding
import androidx.compose.ui.unit.dp
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Backup
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Sync
import androidx.compose.material3.Badge
import androidx.compose.material3.BadgedBox
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import androidx.lifecycle.viewmodel.compose.viewModel
import app.fileyard.backup.BackupStatus
import app.fileyard.backup.BackupWorker
import app.fileyard.sync.SyncWorker

class MainActivity : ComponentActivity() {
    var conflictIntent by mutableStateOf(-1L)
        private set
    /** The browser's answer to a sign-in, from [AuthRedirectActivity]. */
    var signInRedirect by mutableStateOf<String?>(null)
        private set

    override fun onCreate(savedInstanceState: Bundle?) {
        // Targeting 35+ already draws behind the status bar, but the icons keep
        // the platform theme's light colour; this picks them per light/dark mode
        // so they stay readable over the app's light surface.
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        conflictIntent = intent?.getLongExtra("sync_conflict", -1L) ?: -1L
        signInRedirect = intent?.dataString
        setContent {
            FileYardTheme {
                Surface {
                    App()
                }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        conflictIntent = intent.getLongExtra("sync_conflict", -1L)
        signInRedirect = intent.dataString
    }
}

/**
 * Opens [url] in a Custom Tab, or an ordinary tab where the browser has none.
 * A null session is all androidx.browser itself needs to ask for one, so this
 * does without the dependency. Never a WebView: that would let this app read
 * the password, and it has none of the browser's saved sign-ins.
 */
private fun openBrowserTab(activity: MainActivity, url: String): Boolean = try {
    activity.startActivity(
        Intent(Intent.ACTION_VIEW, android.net.Uri.parse(url)).putExtras(
            Bundle().apply { putBinder("android.support.customtabs.extra.SESSION", null) }
        )
    )
    true
} catch (_: android.content.ActivityNotFoundException) {
    false
}

@androidx.compose.runtime.Composable
private fun App() {
    val vm: AppViewModel = viewModel()
    val activity = LocalContext.current as MainActivity

    LaunchedEffect(activity.conflictIntent) {
        if (activity.conflictIntent != -1L) {
            vm.openSync()
        }
    }

    LaunchedEffect(activity.signInRedirect) {
        activity.signInRedirect?.let { vm.finishBrowserSignIn(it) }
    }

    LaunchedEffect(vm.browserUrl) {
        vm.browserUrl?.let { vm.browserOpened(openBrowserTab(activity, it)) }
    }

    val permissions = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions()
    ) { /* A refusal is not fatal: the backup reports what it could not read. */ }

    val filePicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenMultipleDocuments()
    ) { uris -> if (uris.isNotEmpty()) vm.uploadFiles(uris) }

    val folderUploadPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocumentTree()
    ) { uri -> if (uri != null) vm.uploadFolder(uri) }

    val vaultPicker = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocumentTree()
    ) { uri -> if (uri != null) {
        vm.selectedVault(uri)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) permissions.launch(arrayOf(Manifest.permission.POST_NOTIFICATIONS))
    } }

    LaunchedEffect(vm.prefs.signedIn) {
        if (vm.prefs.signedIn) {
            vm.refresh()
            // Re-assert the schedule on every launch. WorkManager keeps it
            // across reboots, but an app that was force-stopped has had its
            // work cancelled by the system and would otherwise show a switch
            // that says "on" above nothing at all.
            BackupWorker.schedule(vm.getApplication(), vm.prefs)
            SyncWorker.schedule(vm.getApplication())
        }
    }

    val current = vm.screen
    if (current is Screen.SignIn) {
        SignInScreen(vm)
        return
    }

    Scaffold(
        bottomBar = {
            // Material's 80dp default is roomy for three items; the icons keep
            // their size and only the padding around them goes.
            val gestureInset = WindowInsets.navigationBars.asPaddingValues().calculateBottomPadding()
            NavigationBar(modifier = androidx.compose.ui.Modifier.height(64.dp + gestureInset)) {
                NavigationBarItem(
                    selected = current is Screen.Sync,
                    onClick = { vm.openSync() },
                    icon = { Icon(Icons.Outlined.Sync, contentDescription = null) },
                    label = { Text("Sync") },
                )
                NavigationBarItem(
                    selected = current is Screen.Home || current is Screen.Browse ||
                        current is Screen.Snapshots || current is Screen.SnapshotBrowse,
                    onClick = { vm.openFiles() },
                    icon = { Icon(Icons.Outlined.Folder, contentDescription = null) },
                    label = { Text("Files") },
                )
                NavigationBarItem(
                    selected = current is Screen.Settings,
                    onClick = { vm.openSettings() },
                    icon = {
                        val backingUp = vm.backupStatus is BackupStatus.Sending || vm.backupStatus is BackupStatus.Moving
                        BadgedBox(badge = { if (backingUp) Badge(containerColor = MaterialTheme.colorScheme.primary) }) {
                            Icon(
                                Icons.Outlined.Backup,
                                contentDescription = if (backingUp) "In progress" else null,
                            )
                        }
                    },
                    label = { Text("Backup") },
                )
            }
        },
    ) { contentPadding ->
        Surface(modifier = androidx.compose.ui.Modifier.padding(contentPadding)) {
            when (val screen = current) {
                is Screen.SignIn -> Unit
                is Screen.Home -> HomeScreen(vm)
                is Screen.Settings -> {
                    BackHandler { vm.closeSettings() }
                    SettingsScreen(vm, onRequestPermissions = { permissions.launch(mediaPermissions()) }, onBack = { vm.closeSettings() })
                }
                is Screen.Sync -> SyncScreen(vm, onChooseVault = { vaultPicker.launch(null) })
                is Screen.Snapshots -> {
                    BackHandler { vm.openFiles() }
                    SnapshotsScreen(vm)
                }
                is Screen.SnapshotBrowse -> {
                    BackHandler { vm.snapshotBack() }
                    SnapshotBrowseScreen(vm, screen.space, screen.snapshot, screen.path)
                }
                is Screen.Browse -> {
                    // Built here rather than alongside the view model: a client cannot
                    // be constructed before there is a server address, and on first
                    // launch there is not one.
                    val thumbs = remember(vm.prefs.serverUrl, vm.prefs.token) { ThumbLoader(vm.client()) }
                    // Disabled at the space root: there is nothing above it to go
                    // "up" to, so back falls through to the system's own behavior.
                    BackHandler(enabled = screen.path.isNotEmpty()) { vm.up() }
                    BrowseScreen(
                        vm, screen.space, screen.path, thumbs,
                        onUploadFiles = { filePicker.launch(arrayOf("*/*")) },
                        onUploadFolder = { folderUploadPicker.launch(null) },
                    )
                }
            }
        }
    }
}

/**
 * The camera-roll permissions for this device.
 *
 * Split at 33, where one storage permission became per-type ones, and
 * notifications became a runtime permission -- without which a foreground
 * upload has no notification to show and the OS refuses to start it.
 */
private fun mediaPermissions(): Array<String> = buildList {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
        add(Manifest.permission.READ_MEDIA_IMAGES)
        add(Manifest.permission.READ_MEDIA_VIDEO)
        add(Manifest.permission.POST_NOTIFICATIONS)
    } else {
        add(Manifest.permission.READ_EXTERNAL_STORAGE)
    }
    add(Manifest.permission.ACCESS_MEDIA_LOCATION)
}.toTypedArray()
