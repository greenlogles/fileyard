package app.fileyard

import android.content.Context
import android.content.SharedPreferences
import app.fileyard.backup.BackupLayout
import app.fileyard.backup.DateFolders

/**
 * Everything the app remembers between launches.
 *
 * Ordinary app-private preferences, not an encrypted store. The file already
 * sits inside the app sandbox on a file-based-encrypted device, so the token is
 * as protected as the keys an encrypted store would need to keep somewhere;
 * `androidx.security-crypto` would add a deprecated dependency for the
 * appearance of more. What actually limits the damage is the credential itself:
 * an app token the server refuses on every account-management endpoint, and
 * which the user can revoke from the web UI.
 */
class Prefs(context: Context) {
    private val sp: SharedPreferences =
        context.applicationContext.getSharedPreferences("fileyard", Context.MODE_PRIVATE)

    var serverUrl: String
        get() = sp.getString(SERVER, "").orEmpty()
        set(v) = sp.edit().putString(SERVER, v).apply()

    var token: String
        get() = sp.getString(TOKEN, "").orEmpty()
        set(v) = sp.edit().putString(TOKEN, v).apply()

    var username: String
        get() = sp.getString(USERNAME, "").orEmpty()
        set(v) = sp.edit().putString(USERNAME, v).apply()

    /**
     * A browser sign-in waiting for its answer, or empty. Stored because the
     * system may end this process while the browser is in front.
     */
    var pendingSignIn: String
        get() = sp.getString(PENDING_SIGN_IN, "").orEmpty()
        set(v) = sp.edit().putString(PENDING_SIGN_IN, v).apply()

    val signedIn: Boolean get() = serverUrl.isNotEmpty() && token.isNotEmpty()

    /** The space the camera roll is backed up into. Empty until chosen. */
    var backupSpaceId: String
        get() = sp.getString(BACKUP_SPACE, "").orEmpty()
        set(v) = sp.edit().putString(BACKUP_SPACE, v).apply()

    var backupSpaceName: String
        get() = sp.getString(BACKUP_SPACE_NAME, "").orEmpty()
        set(v) = sp.edit().putString(BACKUP_SPACE_NAME, v).apply()

    /** Folder within the space that backed-up media lands under. */
    var backupFolder: String
        get() = sp.getString(BACKUP_FOLDER, "Camera").orEmpty()
        set(v) = sp.edit().putString(BACKUP_FOLDER, v).apply()

    /**
     * How the media is arranged under [backupFolder]. A backup that ran before
     * there was a choice keeps the arrangement it has.
     */
    var backupLayout: BackupLayout
        get() {
            val dates = DateFolders.entries.firstOrNull { it.name == sp.getString(BACKUP_DATES, null) }
            return when {
                dates != null -> BackupLayout(sp.getBoolean(BACKUP_PHONE_FOLDERS, true), dates)
                backupEnabled || lastRun.isNotEmpty() -> BackupLayout.ORIGINAL
                else -> BackupLayout.DEFAULT
            }
        }
        set(v) = sp.edit()
            .putString(BACKUP_DATES, v.dates.name)
            .putBoolean(BACKUP_PHONE_FOLDERS, v.phoneFolders)
            .apply()

    /** Asked to move what is on the server into [backupLayout], and not finished. */
    var rearrangeBackup: Boolean
        get() = sp.getBoolean(REARRANGE_BACKUP, false)
        set(v) = sp.edit().putBoolean(REARRANGE_BACKUP, v).apply()

    var backupEnabled: Boolean
        get() = sp.getBoolean(BACKUP_ENABLED, false)
        set(v) {
            // Written down first: once this is on, no stored layout means the original one.
            if (v) backupLayout = backupLayout
            sp.edit().putBoolean(BACKUP_ENABLED, v).apply()
        }

    /**
     * Default on. A camera roll is tens of gigabytes and the person who spends
     * it on mobile data finds out at the end of the month.
     */
    var wifiOnly: Boolean
        get() = sp.getBoolean(WIFI_ONLY, true)
        set(v) = sp.edit().putBoolean(WIFI_ONLY, v).apply()

    var includeVideo: Boolean
        get() = sp.getBoolean(INCLUDE_VIDEO, true)
        set(v) = sp.edit().putBoolean(INCLUDE_VIDEO, v).apply()

    /**
     * MediaStore folder ids chosen for backup, or null when the user never
     * chose, which means every folder. Folders that appear later (a new
     * messaging app's cache) are not added: what goes to the server is opt-in
     * once a choice exists.
     */
    var backupFolders: Set<String>?
        get() = if (sp.contains(BACKUP_FOLDERS)) sp.getStringSet(BACKUP_FOLDERS, emptySet())!!.toSet() else null
        set(v) = sp.edit().apply {
            if (v == null) remove(BACKUP_FOLDERS) else putStringSet(BACKUP_FOLDERS, v.toSet())
        }.apply()

    /** Human-readable outcome of the last backup run, for the home screen. */
    var lastRun: String
        get() = sp.getString(LAST_RUN, "").orEmpty()
        set(v) = sp.edit().putString(LAST_RUN, v).apply()

    /**
     * The space the Files tab last showed, so a cold start lands where the
     * user left off. Not cleared on sign-out: an id from another account or
     * server simply matches nothing and the app falls back to the default.
     */
    var lastSpaceId: String
        get() = sp.getString(LAST_SPACE, "").orEmpty()
        set(v) = sp.edit().putString(LAST_SPACE, v).apply()

    /**
     * Where "Share to FileYard" last sent files, offered first next time.
     * Saved only after a send succeeds.
     */
    var shareSpaceId: String
        get() = sp.getString(SHARE_SPACE, "").orEmpty()
        set(v) = sp.edit().putString(SHARE_SPACE, v).apply()

    /** Folder within [shareSpaceId]; empty is the space root. */
    var shareFolder: String
        get() = sp.getString(SHARE_FOLDER, "").orEmpty()
        set(v) = sp.edit().putString(SHARE_FOLDER, v).apply()

    /** One order for every folder, kept across folders, spaces and launches. */
    var sortBy: SortBy
        get() = runCatching { SortBy.valueOf(sp.getString(SORT_BY, "").orEmpty()) }.getOrDefault(SortBy.NAME)
        set(v) = sp.edit().putString(SORT_BY, v.name).apply()

    var sortDescending: Boolean
        get() = sp.getBoolean(SORT_DESC, false)
        set(v) = sp.edit().putBoolean(SORT_DESC, v).apply()

    fun signOut() {
        // The queue is deliberately left alone: it records what is already on
        // the server, and dropping it would re-upload the entire camera roll on
        // the next sign-in.
        sp.edit()
            .remove(TOKEN)
            .remove(USERNAME)
            .remove(REARRANGE_BACKUP)
            .putBoolean(BACKUP_ENABLED, false)
            .apply()
    }

    private companion object {
        const val SERVER = "serverUrl"
        const val TOKEN = "token"
        const val PENDING_SIGN_IN = "pendingSignIn"
        const val USERNAME = "username"
        const val BACKUP_SPACE = "backupSpaceId"
        const val BACKUP_SPACE_NAME = "backupSpaceName"
        const val BACKUP_FOLDER = "backupFolder"
        const val BACKUP_ENABLED = "backupEnabled"
        const val WIFI_ONLY = "wifiOnly"
        const val INCLUDE_VIDEO = "includeVideo"
        const val LAST_RUN = "lastRun"
        const val BACKUP_FOLDERS = "backupFolders"
        const val BACKUP_DATES = "backupDates"
        const val BACKUP_PHONE_FOLDERS = "backupPhoneFolders"
        const val REARRANGE_BACKUP = "rearrangeBackup"
        const val LAST_SPACE = "lastSpaceId"
        const val SORT_BY = "sortBy"
        const val SORT_DESC = "sortDescending"
        const val SHARE_SPACE = "shareSpaceId"
        const val SHARE_FOLDER = "shareFolder"
    }
}
