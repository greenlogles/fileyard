package xyz.lagoland.dormer.sync

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper

data class SyncMount(
    val id: Long,
    val name: String,
    val treeUri: String,
    val spaceId: String,
    val spaceName: String,
    val remoteRoot: String,
    val enabled: Boolean,
    val lastRun: String,
    val cursor: Long?,
    val state: String,
    val currentPath: String,
    val progressDone: Int,
    val lastError: String,
    val lastSuccess: Long,
)

data class TrackedFile(val path: String, val localTag: String, val remoteETag: String, val isDir: Boolean, val fileId: String = "")

enum class ConflictKind { BOTH_CHANGED, LOCAL_DELETED, REMOTE_DELETED, BOTH_EXIST }

data class SyncConflict(
    val id: Long,
    val mountId: Long,
    val path: String,
    val kind: ConflictKind,
    val localTag: String,
    val remoteETag: String,
    val createdAt: Long,
)

/** Durable sync truth. It deliberately lives outside the selected vault. */
class SyncStore(context: Context) : AutoCloseable {
    private val helper = object : SQLiteOpenHelper(context, "folder-sync.db", null, 3) {
        override fun onCreate(db: SQLiteDatabase) {
            db.execSQL("""CREATE TABLE mount (
                id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, tree_uri TEXT NOT NULL UNIQUE,
                space_id TEXT NOT NULL, space_name TEXT NOT NULL, remote_root TEXT NOT NULL,
                enabled INTEGER NOT NULL DEFAULT 1, last_run TEXT NOT NULL DEFAULT '', cursor INTEGER,
                state TEXT NOT NULL DEFAULT 'idle', current_path TEXT NOT NULL DEFAULT '',
                progress_done INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
                last_success INTEGER NOT NULL DEFAULT 0)""")
            db.execSQL("""CREATE TABLE tracked (
                mount_id INTEGER NOT NULL, path TEXT NOT NULL, local_tag TEXT NOT NULL,
                remote_etag TEXT NOT NULL, is_dir INTEGER NOT NULL, file_id TEXT NOT NULL DEFAULT '',
                PRIMARY KEY (mount_id, path), FOREIGN KEY (mount_id) REFERENCES mount(id) ON DELETE CASCADE)""")
            db.execSQL("""CREATE TABLE conflict (
                id INTEGER PRIMARY KEY AUTOINCREMENT, mount_id INTEGER NOT NULL, path TEXT NOT NULL,
                kind TEXT NOT NULL, local_tag TEXT NOT NULL, remote_etag TEXT NOT NULL,
                created_at INTEGER NOT NULL, UNIQUE(mount_id, path),
                FOREIGN KEY (mount_id) REFERENCES mount(id) ON DELETE CASCADE)""")
        }
        override fun onConfigure(db: SQLiteDatabase) { db.setForeignKeyConstraintsEnabled(true) }
        override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
            if (oldVersion < 2) {
                db.execSQL("ALTER TABLE mount ADD COLUMN cursor INTEGER")
                db.execSQL("ALTER TABLE tracked ADD COLUMN file_id TEXT NOT NULL DEFAULT ''")
            }
            if (oldVersion < 3) {
                db.execSQL("ALTER TABLE mount ADD COLUMN state TEXT NOT NULL DEFAULT 'idle'")
                db.execSQL("ALTER TABLE mount ADD COLUMN current_path TEXT NOT NULL DEFAULT ''")
                db.execSQL("ALTER TABLE mount ADD COLUMN progress_done INTEGER NOT NULL DEFAULT 0")
                db.execSQL("ALTER TABLE mount ADD COLUMN last_error TEXT NOT NULL DEFAULT ''")
                db.execSQL("ALTER TABLE mount ADD COLUMN last_success INTEGER NOT NULL DEFAULT 0")
            }
        }
    }
    private val db get() = helper.writableDatabase

    fun add(name: String, treeUri: String, spaceId: String, spaceName: String, remoteRoot: String): Long =
        db.insertOrThrow("mount", null, ContentValues().apply {
            put("name", name); put("tree_uri", treeUri); put("space_id", spaceId)
            put("space_name", spaceName); put("remote_root", remoteRoot.trim('/'))
        })

    fun mounts(): List<SyncMount> = db.rawQuery(
        "SELECT id,name,tree_uri,space_id,space_name,remote_root,enabled,last_run,cursor,state,current_path,progress_done,last_error,last_success FROM mount ORDER BY name", null
    ).use { c -> buildList { while (c.moveToNext()) add(SyncMount(c.getLong(0), c.getString(1), c.getString(2), c.getString(3), c.getString(4), c.getString(5), c.getInt(6) != 0, c.getString(7), if (c.isNull(8)) null else c.getLong(8), c.getString(9), c.getString(10), c.getInt(11), c.getString(12), c.getLong(13))) } }

    fun mount(id: Long): SyncMount? = mounts().firstOrNull { it.id == id }
    fun removeMount(id: Long) { db.delete("mount", "id=?", arrayOf(id.toString())) }
    fun clear() { db.delete("mount", null, null) }
    fun setEnabled(id: Long, enabled: Boolean) { db.update("mount", ContentValues().apply { put("enabled", enabled) }, "id=?", arrayOf(id.toString())) }
    fun setLastRun(id: Long, value: String) { db.update("mount", ContentValues().apply { put("last_run", value) }, "id=?", arrayOf(id.toString())) }
    fun start(id: Long) = status(id, "running", "", 0, "")
    fun progress(id: Long, path: String, done: Int) = status(id, "running", path, done, "")
    fun succeed(id: Long, summary: String) { db.update("mount", ContentValues().apply {
        put("state", "idle"); put("current_path", ""); put("last_error", "")
        put("last_run", summary); put("last_success", System.currentTimeMillis())
    }, "id=?", arrayOf(id.toString())) }
    fun fail(id: Long, message: String) { db.update("mount", ContentValues().apply {
        put("state", "failed"); put("current_path", ""); put("last_error", message); put("last_run", message)
    }, "id=?", arrayOf(id.toString())) }
    private fun status(id: Long, state: String, path: String, done: Int, error: String) { db.update("mount", ContentValues().apply {
        put("state", state); put("current_path", path); put("progress_done", done); put("last_error", error)
    }, "id=?", arrayOf(id.toString())) }
    fun setCursor(id: Long, cursor: Long?) { db.update("mount", ContentValues().apply { if (cursor == null) putNull("cursor") else put("cursor", cursor) }, "id=?", arrayOf(id.toString())) }

    fun tracked(mountId: Long): Map<String, TrackedFile> = db.rawQuery(
        "SELECT path,local_tag,remote_etag,is_dir,file_id FROM tracked WHERE mount_id=?", arrayOf(mountId.toString())
    ).use { c -> buildMap { while (c.moveToNext()) put(c.getString(0), TrackedFile(c.getString(0), c.getString(1), c.getString(2), c.getInt(3) != 0, c.getString(4))) } }

    fun track(mountId: Long, file: TrackedFile) { db.insertWithOnConflict("tracked", null, ContentValues().apply {
        put("mount_id", mountId); put("path", file.path); put("local_tag", file.localTag)
        put("remote_etag", file.remoteETag); put("is_dir", if (file.isDir) 1 else 0); put("file_id", file.fileId)
    }, SQLiteDatabase.CONFLICT_REPLACE) }
    fun untrack(mountId: Long, path: String) { db.delete("tracked", "mount_id=? AND path=?", arrayOf(mountId.toString(), path)) }
    fun untrackTree(mountId: Long, path: String) {
        val prefix = path.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_")
        db.delete("tracked", "mount_id=? AND (path=? OR path LIKE ? ESCAPE '\\')", arrayOf(mountId.toString(), path, "$prefix/%"))
    }

    fun conflicts(mountId: Long? = null): List<SyncConflict> {
        val where = if (mountId == null) "" else " WHERE mount_id=?"
        val args = mountId?.let { arrayOf(it.toString()) }
        return db.rawQuery("SELECT id,mount_id,path,kind,local_tag,remote_etag,created_at FROM conflict$where ORDER BY created_at", args).use { c ->
            buildList { while (c.moveToNext()) add(SyncConflict(c.getLong(0), c.getLong(1), c.getString(2), ConflictKind.valueOf(c.getString(3)), c.getString(4), c.getString(5), c.getLong(6))) }
        }
    }
    fun conflict(id: Long): SyncConflict? = conflicts().firstOrNull { it.id == id }
    fun addConflict(mountId: Long, path: String, kind: ConflictKind, localTag: String, remoteETag: String): Long {
        db.insertWithOnConflict("conflict", null, ContentValues().apply {
            put("mount_id", mountId); put("path", path); put("kind", kind.name)
            put("local_tag", localTag); put("remote_etag", remoteETag); put("created_at", System.currentTimeMillis())
        }, SQLiteDatabase.CONFLICT_IGNORE)
        return db.rawQuery("SELECT id FROM conflict WHERE mount_id=? AND path=?", arrayOf(mountId.toString(), path)).use { it.moveToFirst(); it.getLong(0) }
    }
    fun resolveConflict(id: Long) { db.delete("conflict", "id=?", arrayOf(id.toString())) }
    override fun close() = helper.close()
}
