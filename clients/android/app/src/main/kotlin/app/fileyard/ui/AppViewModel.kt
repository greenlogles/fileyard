package app.fileyard.ui

import android.app.Application
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import android.net.Uri
import android.provider.OpenableColumns
import androidx.work.WorkInfo
import androidx.work.WorkManager
import app.fileyard.download.DownloadWorker
import java.util.UUID
import app.fileyard.Notifications
import app.fileyard.OpenCache
import app.fileyard.Prefs
import app.fileyard.readUpTo
import app.fileyard.backup.BackupCoverage
import app.fileyard.backup.BackupLayout
import app.fileyard.backup.BackupQueue
import app.fileyard.backup.BackupStatus
import app.fileyard.backup.BackupWorker
import app.fileyard.backup.DeviceFolder
import app.fileyard.backup.MediaScanner
import app.fileyard.backup.Naming
import app.fileyard.backup.misplacedBackups
import app.fileyard.net.ApiException
import app.fileyard.net.FileYardClient
import app.fileyard.net.Entry
import app.fileyard.net.SignIn
import app.fileyard.net.BrowserSignIn
import app.fileyard.net.Discovery
import app.fileyard.net.DiscoveryRecord
import app.fileyard.net.FoundServer
import app.fileyard.net.Snapshot
import app.fileyard.net.Space
import app.fileyard.SortBy
import app.fileyard.sortEntries
import app.fileyard.net.StorageSummary
import app.fileyard.net.Uploader
import app.fileyard.sync.Resolution
import app.fileyard.sync.SyncConflict
import app.fileyard.sync.SyncMount
import app.fileyard.sync.SyncRunner
import app.fileyard.sync.SyncStore
import app.fileyard.sync.SyncWorker
import app.fileyard.sync.DocumentTree
import java.io.IOException

sealed interface Screen {
    data object SignIn : Screen
    data object Home : Screen
    data object Settings : Screen
    data object Sync : Screen
    data class Browse(val space: Space, val path: String) : Screen
    /** Every space with ZFS snapshot history, and what was found for each. */
    data object Snapshots : Screen
    /** A space as it was in [snapshot]; null while its snapshots are being listed. */
    data class SnapshotBrowse(val space: Space, val snapshot: Snapshot?, val path: String) : Screen
}

data class OpenRequest(val uri: Uri, val mimeType: String)
data class NoteRequest(val space: Space, val entry: Entry)
data class ConflictComparison(val local: String?, val remote: String?, val note: String)
data class UploadProgress(val id: String, val name: String, val progress: Int, val done: Boolean)
/** A background download as the browse screen shows it; [total] is -1 when unknown, as for a zip. */
data class DownloadProgress(val id: UUID, val name: String, val received: Long, val total: Long, val waiting: Boolean)

class AppViewModel(app: Application) : AndroidViewModel(app) {
    val prefs = Prefs(app)
    val obsidianInstalled: Boolean = try {
        app.packageManager.getPackageInfo("md.obsidian", 0)
        true
    } catch (_: android.content.pm.PackageManager.NameNotFoundException) { false }

    var screen by mutableStateOf<Screen>(if (prefs.signedIn) Screen.Home else Screen.SignIn)
        private set
    var busy by mutableStateOf(false)

    /** A pull-to-refresh of the listing is running; separate from [busy] so the list stays on screen. */
    var refreshing by mutableStateOf(false)
        private set
    var error by mutableStateOf<String?>(null)
    var challenge by mutableStateOf<String?>(null)
        private set

    /** The sign-in page to open in the browser; the screen opens it and calls [browserOpened]. */
    var browserUrl by mutableStateOf<String?>(null)
        private set
    /** The in-app email and password form is shown instead of the browser sign-in. */
    var passwordForm by mutableStateOf(false)
    /** A server address found in DNS, for the user to accept or ignore. */
    var foundServer by mutableStateOf<FoundServer?>(null)
        private set

    var spaces by mutableStateOf<List<Space>>(emptyList())
        private set
    var entries by mutableStateOf<List<Entry>>(emptyList())
        private set
    var storageSummary by mutableStateOf<StorageSummary?>(null)
        private set
    var backupEnabled by mutableStateOf(prefs.backupEnabled)
        private set
    /** The backup under way, or null. */
    var backupStatus by mutableStateOf<BackupStatus?>(null)
        private set
    /** Null until counted, and when the photos cannot be read. */
    var backupCoverage by mutableStateOf<BackupCoverage?>(null)
        private set
    var backupLayout by mutableStateOf(prefs.backupLayout)
        private set
    /** How many files on the server are not where [backupLayout] would put them. */
    var misplacedBackups by mutableStateOf(0)
        private set
    private var counting: Job? = null
    var lastBackup by mutableStateOf(prefs.lastRun)
        private set
    /** Null until loaded; empty when the media permission is missing or there is no media. */
    var deviceFolders by mutableStateOf<List<DeviceFolder>?>(null)
        private set
    var backupFolders by mutableStateOf(prefs.backupFolders)
        private set
    var openRequest by mutableStateOf<OpenRequest?>(null)
        private set
    var noteRequest by mutableStateOf<NoteRequest?>(null)
        private set
    var shareUrl by mutableStateOf<String?>(null)
        private set
    var syncMounts by mutableStateOf<List<SyncMount>>(emptyList())
        private set
    var syncConflicts by mutableStateOf<List<SyncConflict>>(emptyList())
        private set
    var conflictComparison by mutableStateOf<ConflictComparison?>(null)
        private set
    var selectedVaultUri by mutableStateOf<Uri?>(null)
        private set

    var currentSpaceId by mutableStateOf(prefs.lastSpaceId.ifEmpty { null })
        private set
    var sortBy by mutableStateOf(prefs.sortBy)
        private set
    var sortDescending by mutableStateOf(prefs.sortDescending)
        private set
    var selected by mutableStateOf<Set<String>>(emptySet())
        private set
    var searchQuery by mutableStateOf("")
        private set
    var uploads by mutableStateOf<List<UploadProgress>>(emptyList())
        private set

    /**
     * Per space id, its snapshots or why they could not be listed. A space
     * missing from the map is still loading. Each space is asked on its own,
     * so one unreadable dataset does not hide the others.
     */
    var snapshotSpaces by mutableStateOf<Map<String, Result<List<Snapshot>>>>(emptyMap())
        private set
    /** The snapshots of the space in [Screen.SnapshotBrowse], newest first. */
    var spaceSnapshots by mutableStateOf<List<Snapshot>>(emptyList())
        private set
    var snapshotEntries by mutableStateOf<List<Entry>>(emptyList())
        private set

    /** [entries], narrowed to [searchQuery] and in the chosen order. What the file list actually shows. */
    val visibleEntries: List<Entry>
        get() {
            val q = searchQuery.trim()
            val shown = if (q.isEmpty()) entries else entries.filter { it.name.contains(q, ignoreCase = true) }
            return sortEntries(shown, sortBy, sortDescending)
        }

    /** Choosing the current key again flips its direction, as a column header does. */
    fun sort(by: SortBy) {
        sortDescending = if (by == sortBy) !sortDescending else false
        sortBy = by
        prefs.sortBy = sortBy
        prefs.sortDescending = sortDescending
    }

    /**
     * Rebuilt from preferences rather than held, so that a sign-out or a
     * changed server cannot leave a client behind that is still authenticated
     * against the old one.
     */
    fun client(): FileYardClient = FileYardClient(prefs.serverUrl, prefs.token.ifEmpty { null })

    private val discovery = Discovery(app)

    fun discoverServer() {
        viewModelScope.launch {
            val found = withContext(Dispatchers.IO) { discovery.onThisNetwork() }
            if (found != null && foundServer == null) foundServer = found
        }
    }

    /**
     * Looks up a typed domain before anything is sent to it, because the
     * domain itself may be another website. An address found this way stops
     * the sign-in until the user accepts it.
     */
    private suspend fun requireAddress(typed: String) {
        val domain = DiscoveryRecord.typedDomain(typed) ?: return
        val found = discovery.forDomain(domain)
        if (found != null) {
            foundServer = found
            throw IllegalStateException("Check the server found for $domain and choose Use this address.")
        }
        if ('@' in typed) throw IllegalStateException("No FileYard address is published for $domain. Enter the server address.")
    }

    fun signInWithBrowser(url: String) = work {
        requireAddress(url)
        // Asked first, so an unreachable or older server is reported here
        // rather than as an error page in the browser.
        val c = FileYardClient(url)
        if (!c.supportsBrowserSignIn()) {
            passwordForm = true
            throw IllegalStateException("This server is too old for browser sign-in. Use your email and password here.")
        }
        val started = BrowserSignIn.start(c.base.toString())
        prefs.pendingSignIn = started.toJson()
        browserUrl = started.authorizeUrl(deviceName())
    }

    fun browserOpened(opened: Boolean) {
        browserUrl = null
        if (!opened) {
            passwordForm = true
            error = "No browser could be opened. Use your email and password here."
        }
    }

    fun finishBrowserSignIn(redirect: String) {
        val started = BrowserSignIn.fromJson(prefs.pendingSignIn) ?: return
        val code = when (val r = started.read(redirect)) {
            BrowserSignIn.Result.Foreign -> return
            BrowserSignIn.Result.Refused -> {
                prefs.pendingSignIn = ""
                error = "The sign-in was cancelled."
                return
            }
            is BrowserSignIn.Result.Code -> r.code
        }
        prefs.pendingSignIn = ""
        work {
            val c = FileYardClient(started.server)
            val account = try {
                c.redeem(started, code)
            } catch (e: ApiException) {
                if (e.status != 400) throw e
                throw IllegalStateException("That sign-in has expired. Try again.")
            }
            signedIn(c, c.token!!, account)
        }
    }

    fun signIn(url: String, email: String, password: String) = work {
        requireAddress(url)
        val c = FileYardClient(url)
        when (val r = c.signIn(email, password)) {
            is SignIn.TwoFactorRequired -> {
                pending = c
                challenge = r.challenge
            }
            is SignIn.Complete -> finishSignIn(c, url, r.username, email)
        }
    }

    fun verifyTwoFactor(code: String) = work {
        val c = pending ?: throw IllegalStateException("no sign-in in progress")
        when (val r = c.verifyTwoFactor(challenge!!, code)) {
            is SignIn.TwoFactorRequired -> throw IllegalStateException("that code was not accepted")
            is SignIn.Complete -> finishSignIn(c, c.base.toString(), r.username, "")
        }
    }

    private var pending: FileYardClient? = null

    private fun finishSignIn(c: FileYardClient, url: String, username: String, email: String) {
        // Trade the session for an app token straight away, and keep only the
        // token: it is the credential the server refuses on account management,
        // so a lost phone cannot be used to lock its owner out.
        val token = c.createToken(deviceName())
        c.forgetSession()
        signedIn(c, token, username.ifEmpty { email })
    }

    private fun signedIn(c: FileYardClient, token: String, username: String) {
        prefs.serverUrl = c.base.toString().trimEnd('/')
        prefs.token = token
        prefs.username = username
        pending = null
        challenge = null
        foundServer = null
        screen = Screen.Home
        refresh()
    }

    fun refresh() = work {
        val c = client()
        spaces = c.spaces()
        loadStorage(c)
        if (prefs.backupSpaceId.isEmpty()) {
            // Default to the personal space, which is the one a phone's camera
            // roll belongs in. It may not exist (disabled by the server, or
            // deleted); then the user picks one.
            spaces.firstOrNull { it.isPersonal }?.let {
                prefs.backupSpaceId = it.id
                prefs.backupSpaceName = it.name
            }
        }
        refreshSyncState()

        // Files has no space-picker screen of its own -- Screen.Home is only
        // the moment before the first space is known. Land in it as soon as
        // one is.
        if (screen is Screen.Home && spaces.isNotEmpty()) openFiles()
    }

    /**
     * On its own rather than inside [refresh]: the server adds up every file
     * to answer, and the file list must not wait for a figure in the drawer.
     */
    private fun loadStorage(c: FileYardClient) {
        viewModelScope.launch {
            val summary = withContext(Dispatchers.IO) { runCatching { c.storage() }.getOrNull() }
            // Dropped if the user signed out or changed accounts meanwhile.
            if (c.token == prefs.token) storageSummary = summary
        }
    }

    /**
     * Navigates first, then loads.
     *
     * The other order -- list, and move only if it worked -- traps the user: a
     * folder deleted from another device answers 404, the screen never changes,
     * and Back appears to be broken because it is trying to leave a folder that
     * also cannot be listed. Being somewhere with an error on screen is a place
     * you can leave.
     */
    fun open(space: Space, path: String) {
        screen = Screen.Browse(space, path)
        currentSpaceId = space.id
        prefs.lastSpaceId = space.id
        entries = emptyList()
        selected = emptySet()
        searchQuery = ""
        work { entries = client().listAll(space.id, path) }
    }

    /**
     * Re-reads the folder in place for pull-to-refresh. Unlike [open] it keeps
     * the current entries and selection until the new listing arrives, so the
     * screen does not blank, and drops the result if the user navigated away.
     */
    fun reload(space: Space, path: String) {
        if (refreshing) return
        refreshing = true
        viewModelScope.launch {
            try {
                val fresh = withContext(Dispatchers.IO) { client().listAll(space.id, path) }
                val now = screen
                if (now is Screen.Browse && now.space.id == space.id && now.path == path) {
                    entries = fresh
                    val paths = fresh.mapTo(HashSet()) { it.path }
                    selected = selected.filterTo(HashSet()) { it in paths }
                    error = null
                }
            } catch (e: ApiException) {
                error = if (e.isForbidden) "The server refused that." else e.message
            } catch (e: Exception) {
                error = e.message ?: e.javaClass.simpleName
            } finally {
                refreshing = false
            }
        }
    }

    /** The Files tab: back to the space last browsed, or the default space if none yet. */
    fun openFiles() {
        if (screen is Screen.Browse) return
        val space = spaces.firstOrNull { it.id == currentSpaceId }
            ?: spaces.firstOrNull { it.isPersonal }
            ?: spaces.firstOrNull()
        if (space != null) open(space, "") else { screen = Screen.Home; refresh() }
    }

    fun toggleSelect(path: String) {
        selected = if (path in selected) selected - path else selected + path
    }

    fun clearSelection() { selected = emptySet() }

    fun search(query: String) { searchQuery = query }

    /** Saves a file into the device's Downloads folder in the background; see [DownloadWorker]. */
    fun download(space: Space, entry: Entry) {
        DownloadWorker.file(getApplication(), space.id, entry.path, entry.name, entry.mimeType)
    }

    /**
     * Markdown opens in the app's own editor; anything else is downloaded into
     * the app cache and offered to a compatible app.
     */
    fun openFile(space: Space, entry: Entry) {
        if (app.fileyard.notes.NoteActivity.isNote(entry.name)) noteRequest = NoteRequest(space, entry)
        else openExternally(space, entry)
    }

    fun consumeNoteRequest() { noteRequest = null }

    private fun openExternally(space: Space, entry: Entry) = work {
        val uri = client().open(space.id, entry.path).use { body ->
            OpenCache.save(getApplication(), space.id, entry.path, entry.etag, entry.name, body.byteStream())
        }
        openRequest = OpenRequest(uri, entry.mimeType.ifEmpty { "application/octet-stream" })
    }

    fun consumeOpenRequest() { openRequest = null }

    fun share(space: Space, entry: Entry) = work {
        shareUrl = client().createShareLink(space.id, entry.path)
        notice = "Share link created for ${entry.name}"
    }

    fun consumeShareUrl() { shareUrl = null }

    fun reportError(message: String) { error = message }

    fun rename(space: Space, entry: Entry, name: String) {
        val clean = name.trim()
        if (clean.isEmpty() || clean.contains('/')) {
            error = "Enter a name without a slash"
            return
        }
        move(space, entry, parentPath(entry.path), clean)
    }

    fun move(space: Space, entry: Entry, destinationFolder: String, name: String = entry.name) {
        val folder = destinationFolder.trim().trim('/')
        val to = if (folder.isEmpty()) name else "$folder/$name"
        if (to == entry.path) return
        work {
            client().move(space.id, entry.path, to)
            notice = "Moved ${entry.name}"
            val s = screen
            if (s is Screen.Browse && s.space.id == space.id) entries = client().listAll(space.id, s.path)
        }
    }

    fun delete(space: Space, entry: Entry) = work {
        client().delete(space.id, entry.path)
        notice = "Moved ${entry.name} to trash"
        val s = screen
        if (s is Screen.Browse && s.space.id == space.id) entries = client().listAll(space.id, s.path)
    }

    fun createFolder(space: Space, parentPath: String, name: String) {
        val clean = name.trim()
        if (clean.isEmpty() || clean.contains('/')) {
            error = "Enter a name without a slash"
            return
        }
        val path = if (parentPath.isEmpty()) clean else "$parentPath/$clean"
        work {
            val c = client()
            c.createFolder(space.id, path)
            notice = "Created $clean"
            val s = screen
            if (s is Screen.Browse && s.space.id == space.id && s.path == parentPath) entries = c.listAll(space.id, parentPath)
        }
    }

    /** Creates an empty note or text file and opens it in the editor. [extension] is used when the name has none of its own. */
    fun createTextFile(space: Space, parentPath: String, name: String, extension: String) {
        var clean = name.trim()
        if (clean.isEmpty() || clean.contains('/')) {
            error = "Enter a name without a slash"
            return
        }
        if (!app.fileyard.notes.NoteActivity.isNote(clean)) clean += extension
        val path = if (parentPath.isEmpty()) clean else "$parentPath/$clean"
        work {
            val c = client()
            // Create-only: an existing file of that name is refused, never emptied.
            val entry = try {
                c.createEmpty(space.id, path)
            } catch (e: ApiException) {
                if (e.isConflict) { error = "$clean already exists here"; return@work }
                throw e
            }
            val s = screen
            if (s is Screen.Browse && s.space.id == space.id && s.path == parentPath) entries = c.listAll(space.id, parentPath)
            noteRequest = NoteRequest(space, entry)
        }
    }

    fun bulkDelete(space: Space, path: String) {
        val paths = selected
        if (paths.isEmpty()) return
        work {
            val c = client()
            paths.forEach { c.delete(space.id, it) }
            notice = "Deleted ${paths.size} item(s)"
            selected = emptySet()
            entries = c.listAll(space.id, path)
        }
    }

    fun bulkDownload(space: Space) {
        val paths = selected.toList()
        if (paths.isEmpty()) return
        DownloadWorker.zip(getApplication(), space.id, paths, "fileyard-export-${System.currentTimeMillis()}.zip")
        selected = emptySet()
    }

    /**
     * Uploads documents picked from outside the app into the folder currently
     * being browsed, one coroutine per file so several can progress at once.
     *
     * Mirrors [app.fileyard.ui.ShareActivity]'s send(): a picked URI
     * carries a display name and size and nothing else dependable, and the size
     * is what the resumable upload must declare up front.
     */
    fun uploadFiles(uris: List<Uri>) {
        val s = screen
        if (s !is Screen.Browse) return
        uris.forEach { uri -> uploadOne(s.space, s.path, uri) }
    }

    private fun uploadOne(space: Space, folderPath: String, uri: Uri) {
        val progressId = "u-${System.nanoTime()}-${uri.hashCode()}"
        viewModelScope.launch {
            try {
                val resolver = getApplication<android.app.Application>().contentResolver
                var name = "upload"
                var size = -1L
                resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)
                    ?.use { c ->
                        if (c.moveToFirst()) {
                            val n = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                            val sz = c.getColumnIndex(OpenableColumns.SIZE)
                            if (n >= 0 && !c.isNull(n)) name = c.getString(n)
                            if (sz >= 0 && !c.isNull(sz)) size = c.getLong(sz)
                        }
                    }
                if (size < 0) throw IOException("$name: the app that shared this did not say how large it is")

                uploads = uploads + UploadProgress(progressId, name, 0, false)

                val uniqueName = withContext(Dispatchers.IO) {
                    val c = client()
                    val existing = entries.associate { it.name to it.size }
                    val uniqueName = Naming.uniqueName(Naming.sanitize(name), size, existing)
                    val dest = if (folderPath.isEmpty()) uniqueName else "$folderPath/$uniqueName"

                    Uploader(c).upload(space.id, dest, size, onProgress = { sent, total ->
                        val pct = if (total <= 0) 0 else (sent * 100 / total).toInt()
                        uploads = uploads.map { if (it.id == progressId) it.copy(progress = pct) else it }
                    }) {
                        resolver.openInputStream(uri) ?: throw IOException("cannot read $name")
                    }
                    val s = screen
                    if (s is Screen.Browse && s.space.id == space.id && s.path == folderPath) entries = c.listAll(space.id, folderPath)
                    uniqueName
                }
                uploads = uploads.map { if (it.id == progressId) it.copy(progress = 100, done = true) else it }
                notice = "Uploaded $uniqueName"
            } catch (e: Exception) {
                error = e.message ?: e.javaClass.simpleName
            } finally {
                delay(700)
                uploads = uploads.filterNot { it.id == progressId }
            }
        }
    }

    /**
     * Uploads a whole locally-picked folder tree into the folder currently
     * being browsed, recreating its subfolders on the server first so files
     * do not race their own parent directory.
     */
    fun uploadFolder(treeUri: Uri) {
        val s = screen
        if (s !is Screen.Browse) return
        work {
            val resolver = getApplication<android.app.Application>().contentResolver
            val tree = app.fileyard.sync.DocumentTree(resolver, treeUri)
            val docs = tree.scan().values.sortedBy { it.path }
            val c = client()
            docs.filter { it.isDir }.forEach { c.createFolder(s.space.id, join(s.path, it.path)) }
            docs.filterNot { it.isDir }.forEach { doc ->
                Uploader(c).upload(s.space.id, join(s.path, doc.path), doc.size) { tree.open(doc) }
            }
            notice = "Uploaded ${docs.count { !it.isDir }} file(s)"
            entries = c.listAll(s.space.id, s.path)
        }
    }

    private fun join(folder: String, relative: String) = if (folder.isEmpty()) relative else "$folder/$relative"

    var notice by mutableStateOf<String?>(null)

    var downloads by mutableStateOf<List<DownloadProgress>>(emptyList())
        private set
    /** Downloads seen unfinished in this process, so only their completion is announced, once. */
    private val watchedDownloads = mutableSetOf<UUID>()

    init {
        viewModelScope.launch {
            BackupWorker.status(app).collect {
                backupStatus = it
                if (it == null) loadBackupCoverage()
            }
        }
        viewModelScope.launch(Dispatchers.IO) {
            try { DownloadWorker.sweep(getApplication()) } catch (_: Exception) {}
        }
        viewModelScope.launch {
            WorkManager.getInstance(app).getWorkInfosByTagFlow(DownloadWorker.TAG).collect { infos ->
                val unfinished = infos.filterNot { it.state.isFinished }
                downloads = unfinished.map {
                    DownloadProgress(
                        it.id,
                        DownloadWorker.nameOf(it),
                        it.progress.getLong(DownloadWorker.KEY_RECEIVED, 0),
                        it.progress.getLong(DownloadWorker.KEY_TOTAL, -1),
                        waiting = it.state != WorkInfo.State.RUNNING,
                    )
                }
                infos.filter { it.id in watchedDownloads && it.state.isFinished }.forEach {
                    val name = it.outputData.getString(DownloadWorker.KEY_NAME) ?: DownloadWorker.nameOf(it)
                    when (it.state) {
                        WorkInfo.State.SUCCEEDED -> notice = "Saved $name to Downloads"
                        WorkInfo.State.FAILED -> error = "$name: ${it.outputData.getString(DownloadWorker.KEY_ERROR) ?: "download failed"}"
                        else -> {}
                    }
                    watchedDownloads -= it.id
                }
                watchedDownloads += unfinished.map { it.id }
            }
        }
    }

    fun cancelDownload(id: UUID) = DownloadWorker.cancel(getApplication(), id)

    // ---- ZFS snapshots, read-only ----------------------------------------

    fun openSnapshots() {
        screen = Screen.Snapshots
        selected = emptySet()
        error = null
        snapshotSpaces = emptyMap()
        spaces.filter { it.snapshots }.forEach { space ->
            viewModelScope.launch {
                val result = withContext(Dispatchers.IO) { runCatching { client().snapshots(space.id) } }
                snapshotSpaces = snapshotSpaces + (space.id to result)
            }
        }
    }

    /** Opens [space] at its newest snapshot. Navigates first, as [open] does. */
    fun openSnapshotSpace(space: Space, path: String = "") {
        screen = Screen.SnapshotBrowse(space, null, path)
        spaceSnapshots = emptyList()
        snapshotEntries = emptyList()
        selected = emptySet()
        work {
            val list = client().snapshots(space.id)
            spaceSnapshots = list
            val newest = list.firstOrNull()
            if (newest == null) {
                error = "${space.name} has no snapshots yet."
                return@work
            }
            if (screen != Screen.SnapshotBrowse(space, null, path)) return@work
            screen = Screen.SnapshotBrowse(space, newest, path)
            snapshotEntries = client().listSnapshot(space.id, newest.name, path)
        }
    }

    fun openSnapshot(space: Space, snapshot: Snapshot, path: String) {
        val target = Screen.SnapshotBrowse(space, snapshot, path)
        screen = target
        snapshotEntries = emptyList()
        selected = emptySet()
        work {
            val fresh = client().listSnapshot(space.id, snapshot.name, path)
            // Dropped if the user moved on while it loaded.
            if (screen == target) snapshotEntries = fresh
        }
    }

    /** Up a folder in the snapshot, or back to the list of spaces at its root. */
    fun snapshotBack() {
        val s = screen as? Screen.SnapshotBrowse ?: return
        if (s.path.isNotEmpty() && s.snapshot != null) openSnapshot(s.space, s.snapshot, parentPath(s.path))
        else openSnapshots()
    }

    fun downloadFromSnapshot(space: Space, snapshot: Snapshot, entry: Entry) {
        DownloadWorker.file(getApplication(), space.id, entry.path, entry.name, entry.mimeType, snapshot.name)
        notice = "Saving ${entry.name} to Downloads"
    }

    /** One selected file downloads as itself; anything more as one zip named after the snapshot. */
    fun bulkDownloadFromSnapshot(space: Space, snapshot: Snapshot) {
        val paths = selected.toList()
        if (paths.isEmpty()) return
        val only = paths.singleOrNull()?.let { p -> snapshotEntries.firstOrNull { it.path == p && !it.isDir } }
        if (only != null) {
            downloadFromSnapshot(space, snapshot, only)
        } else {
            val name = "${space.slug.ifEmpty { "fileyard" }}-${snapshot.name}.zip".replace(Regex("""[/\\:*?"<>|]"""), "-")
            DownloadWorker.zip(getApplication(), space.id, paths, name, snapshot.name)
            notice = "Saving $name to Downloads"
        }
        selected = emptySet()
    }

    fun up() {
        val s = screen
        if (s !is Screen.Browse || s.path.isEmpty()) return
        open(s.space, s.path.substringBeforeLast('/', ""))
    }

    fun setBackupSpace(space: Space) {
        prefs.backupSpaceId = space.id
        prefs.backupSpaceName = space.name
        // It was asked for in the other space.
        prefs.rearrangeBackup = false
        reschedule()
    }

    fun updateBackupEnabled(on: Boolean) {
        prefs.backupEnabled = on
        backupEnabled = on
        reschedule()
    }

    fun setWifiOnly(on: Boolean) {
        prefs.wifiOnly = on
        reschedule()
    }

    fun setIncludeVideo(on: Boolean) {
        prefs.includeVideo = on
        loadDeviceFolders()
        loadBackupCoverage()
    }

    /** Counts what is on the phone now, and rereads what the last run recorded. */
    fun loadBackupCoverage() {
        lastBackup = prefs.lastRun
        // A run that cannot succeed turns the backup off.
        backupEnabled = prefs.backupEnabled
        countMisplacedBackups()
        viewModelScope.launch {
            backupCoverage = try {
                withContext(Dispatchers.IO) {
                    val items = MediaScanner(getApplication()).scan(prefs.includeVideo, prefs.backupFolders)
                    val queue = BackupQueue(getApplication())
                    try {
                        BackupCoverage(items.count { queue.isUploaded(it.id, it.size) }, items.size)
                    } finally {
                        queue.close()
                    }
                }.takeIf { it.onPhone > 0 }
            } catch (_: SecurityException) {
                null
            }
        }
    }

    fun loadDeviceFolders() {
        viewModelScope.launch {
            deviceFolders = try {
                withContext(Dispatchers.IO) { MediaScanner(getApplication()).folders(prefs.includeVideo) }
            } catch (e: SecurityException) {
                emptyList()
            }
        }
    }

    fun chooseBackupFolders(ids: Set<String>) {
        prefs.backupFolders = ids
        backupFolders = ids
        loadBackupCoverage()
    }

    /**
     * Blank is left as-is rather than forced back to "Camera" here: [Naming]
     * already falls back to "Camera" for an empty folder, so a device mid-typing
     * a name does not get overwritten out from under it.
     */
    fun setBackupFolder(folder: String) {
        prefs.backupFolder = folder
        // Not on every letter of a name being typed.
        countMisplacedBackups(after = 500)
    }

    fun updateBackupLayout(layout: BackupLayout) {
        prefs.backupLayout = layout
        backupLayout = layout
        countMisplacedBackups()
    }

    private fun countMisplacedBackups(after: Long = 0) {
        counting?.cancel()
        counting = viewModelScope.launch {
            delay(after)
            misplacedBackups = try {
                withContext(Dispatchers.IO) {
                    val queue = BackupQueue(getApplication())
                    try {
                        misplacedBackups(prefs, MediaScanner(getApplication()), queue).size
                    } finally {
                        queue.close()
                    }
                }
            } catch (_: SecurityException) {
                0
            }
        }
    }

    /** Moves what is already on the server into [backupLayout], then backs up as usual. */
    fun rearrangeBackups() {
        prefs.rearrangeBackup = true
        backUpNow()
    }

    fun openSettings() { screen = Screen.Settings }

    fun openSync() { screen = Screen.Sync; work { refreshSyncState() } }

    fun selectedVault(uri: Uri) {
        try {
            getApplication<Application>().contentResolver.takePersistableUriPermission(
                uri, android.content.Intent.FLAG_GRANT_READ_URI_PERMISSION or android.content.Intent.FLAG_GRANT_WRITE_URI_PERMISSION
            )
            selectedVaultUri = uri
            screen = Screen.Sync
        } catch (e: SecurityException) { error = "FileYard needs lasting read and write access to that folder" }
    }

    fun cancelSelectedVault() { selectedVaultUri = null }

    fun addSyncMount(name: String, space: Space?, remoteRoot: String, newSpaceName: String = "") {
        val uri = selectedVaultUri ?: return
        work {
            val target = if (newSpaceName.isNotBlank()) client().createSpace(newSpaceName.trim())
                else requireNotNull(space) { "choose a space" }
            SyncStore(getApplication()).use { it.add(name.trim(), uri.toString(), target.id, target.name, remoteRoot) }
            selectedVaultUri = null
            refreshSyncState()
            SyncWorker.schedule(getApplication())
            SyncWorker.runNow(getApplication())
            notice = "Folder sync added"
        }
    }

    fun setSyncEnabled(mount: SyncMount, enabled: Boolean) {
        SyncStore(getApplication()).use { it.setEnabled(mount.id, enabled) }
        refreshSyncState()
    }

    fun removeSyncMount(mount: SyncMount) = work {
        SyncStore(getApplication()).use { it.removeMount(mount.id) }
        releaseTreePermission(mount.treeUri)
        refreshSyncState()
    }

    fun syncNow() { SyncWorker.runNow(getApplication()); notice = "Sync requested" }
    fun retrySync(mount: SyncMount) { SyncWorker.runNow(getApplication(), mount.id); notice = "Retry requested for ${mount.name}" }

    fun loadConflictComparison(conflict: SyncConflict) = work {
        conflictComparison = null
        val mount = syncMounts.firstOrNull { it.id == conflict.mountId } ?: return@work
        if (!conflict.path.endsWith(".md", ignoreCase = true)) {
            conflictComparison = ConflictComparison(null, null, "Binary comparison is not available. Phone tag: ${conflict.localTag.ifEmpty { "missing" }} · Server etag: ${conflict.remoteETag.ifEmpty { "missing" }}")
            return@work
        }
        val tree = DocumentTree(getApplication<Application>().contentResolver, Uri.parse(mount.treeUri))
        val local = tree.scan()[conflict.path]?.let { doc -> tree.open(doc).use { String(it.readUpTo(256 * 1024), Charsets.UTF_8) } }
        val remotePath = listOf(mount.remoteRoot, conflict.path).filter { it.isNotEmpty() }.joinToString("/")
        val remote = runCatching { client().open(mount.spaceId, remotePath).use { String(it.byteStream().readUpTo(256 * 1024), Charsets.UTF_8) } }.getOrNull()
        conflictComparison = ConflictComparison(local, remote, "Markdown preview is limited to 256 KiB per copy.")
    }

    fun clearConflictComparison() { conflictComparison = null }

    fun resolveConflict(conflict: SyncConflict, resolution: Resolution, rename: String = "") = work {
        SyncStore(getApplication()).use { store -> SyncRunner(getApplication(), client(), store).resolve(conflict.id, resolution, rename) }
        Notifications.dismissSyncConflict(getApplication(), conflict.id)
        refreshSyncState()
        SyncWorker.runNow(getApplication())
    }

    private fun refreshSyncState() {
        SyncStore(getApplication()).use {
            syncMounts = it.mounts()
            syncConflicts = it.conflicts()
        }
    }

    fun closeSettings() { openFiles() }

    fun backUpNow() = BackupWorker.runNow(getApplication(), prefs)

    private fun reschedule() = BackupWorker.schedule(getApplication(), prefs)

    fun signOut() {
        SyncStore(getApplication()).use { store ->
            store.mounts().forEach { releaseTreePermission(it.treeUri) }
            store.clear()
        }
        prefs.signOut()
        backupEnabled = false
        BackupWorker.schedule(getApplication(), prefs)
        SyncWorker.schedule(getApplication())
        spaces = emptyList()
        storageSummary = null
        entries = emptyList()
        selected = emptySet()
        searchQuery = ""
        uploads = emptyList()
        currentSpaceId = null
        screen = Screen.SignIn
    }

    private fun releaseTreePermission(value: String) {
        runCatching {
            getApplication<Application>().contentResolver.releasePersistableUriPermission(
                Uri.parse(value),
                android.content.Intent.FLAG_GRANT_READ_URI_PERMISSION or android.content.Intent.FLAG_GRANT_WRITE_URI_PERMISSION,
            )
        }
    }

    private fun work(block: suspend () -> Unit) {
        viewModelScope.launch {
            busy = true
            error = null
            notice = null
            try {
                withContext(Dispatchers.IO) { block() }
            } catch (e: ApiException) {
                error = when {
                    e.isUnauthorized -> "That did not sign in. Check the address, email and password."
                    e.isForbidden -> "The server refused that."
                    else -> e.message
                }
            } catch (_: javax.net.ssl.SSLHandshakeException) {
                error = UNTRUSTED
            } catch (_: javax.net.ssl.SSLPeerUnverifiedException) {
                error = UNTRUSTED
            } catch (e: Exception) {
                error = e.message ?: e.javaClass.simpleName
            } finally {
                busy = false
            }
        }
    }

    private fun deviceName(): String {
        val model = android.os.Build.MODEL.orEmpty()
        return if (model.isEmpty()) "Android" else model
    }

    private fun parentPath(path: String): String = path.substringBeforeLast('/', "")

    private companion object {
        const val UNTRUSTED = "This phone does not trust the server's certificate, or it is for another " +
            "address. Install your certificate authority in Android's security settings, or use the " +
            "server's http:// address."
    }
}
