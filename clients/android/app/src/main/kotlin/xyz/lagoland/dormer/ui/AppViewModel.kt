package xyz.lagoland.dormer.ui

import android.app.Application
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import xyz.lagoland.dormer.Downloads
import xyz.lagoland.dormer.Prefs
import xyz.lagoland.dormer.backup.BackupQueue
import xyz.lagoland.dormer.backup.BackupWorker
import xyz.lagoland.dormer.net.ApiException
import xyz.lagoland.dormer.net.DormerClient
import xyz.lagoland.dormer.net.Entry
import xyz.lagoland.dormer.net.SignIn
import xyz.lagoland.dormer.net.Space

sealed interface Screen {
    data object SignIn : Screen
    data object Home : Screen
    data class Browse(val space: Space, val path: String) : Screen
}

class AppViewModel(app: Application) : AndroidViewModel(app) {
    val prefs = Prefs(app)

    var screen by mutableStateOf<Screen>(if (prefs.signedIn) Screen.Home else Screen.SignIn)
        private set
    var busy by mutableStateOf(false)
        private set
    var error by mutableStateOf<String?>(null)
    var challenge by mutableStateOf<String?>(null)
        private set

    var spaces by mutableStateOf<List<Space>>(emptyList())
        private set
    var entries by mutableStateOf<List<Entry>>(emptyList())
        private set
    var uploadedCount by mutableStateOf(0)
        private set

    /**
     * Rebuilt from preferences rather than held, so that a sign-out or a
     * changed server cannot leave a client behind that is still authenticated
     * against the old one.
     */
    fun client(): DormerClient = DormerClient(prefs.serverUrl, prefs.token.ifEmpty { null })

    fun signIn(url: String, email: String, password: String) = work {
        val c = DormerClient(url)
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

    private var pending: DormerClient? = null

    private fun finishSignIn(c: DormerClient, url: String, username: String, email: String) {
        // Trade the session for an app token straight away, and keep only the
        // token: it is the credential the server refuses on account management,
        // so a lost phone cannot be used to lock its owner out.
        val token = c.createToken(deviceName())
        c.forgetSession()

        prefs.serverUrl = c.base.toString().trimEnd('/')
        prefs.token = token
        prefs.username = username.ifEmpty { email }
        pending = null
        challenge = null
        screen = Screen.Home
        refresh()
    }

    fun refresh() = work {
        val c = client()
        spaces = c.spaces()
        uploadedCount = BackupQueue(getApplication()).let { q ->
            val n = q.uploadedCount()
            q.close()
            n
        }
        if (prefs.backupSpaceId.isEmpty()) {
            // Default to the personal space, which is the one a phone's camera
            // roll belongs in and the only one guaranteed to exist.
            spaces.firstOrNull { it.isPersonal }?.let {
                prefs.backupSpaceId = it.id
                prefs.backupSpaceName = it.name
            }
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
        entries = emptyList()
        work { entries = client().listAll(space.id, path) }
    }

    /** Saves a file into the device's Downloads folder. */
    fun download(space: Space, entry: Entry) = work {
        val name = client().open(space.id, entry.path).use { body ->
            Downloads.save(getApplication(), entry.name, entry.mimeType, body.byteStream())
        }
        notice = "Saved $name to Downloads"
    }

    var notice by mutableStateOf<String?>(null)

    fun up() {
        val s = screen
        if (s !is Screen.Browse) return
        if (s.path.isEmpty()) {
            screen = Screen.Home
            return
        }
        open(s.space, s.path.substringBeforeLast('/', ""))
    }

    fun setBackupSpace(space: Space) {
        prefs.backupSpaceId = space.id
        prefs.backupSpaceName = space.name
        reschedule()
    }

    fun setBackupEnabled(on: Boolean) {
        prefs.backupEnabled = on
        reschedule()
    }

    fun setWifiOnly(on: Boolean) {
        prefs.wifiOnly = on
        reschedule()
    }

    fun setIncludeVideo(on: Boolean) {
        prefs.includeVideo = on
    }

    fun backUpNow() = BackupWorker.runNow(getApplication(), prefs)

    private fun reschedule() = BackupWorker.schedule(getApplication(), prefs)

    fun signOut() {
        prefs.signOut()
        BackupWorker.schedule(getApplication(), prefs)
        spaces = emptyList()
        entries = emptyList()
        screen = Screen.SignIn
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
}
