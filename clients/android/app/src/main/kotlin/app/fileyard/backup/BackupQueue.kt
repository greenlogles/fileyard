package app.fileyard.backup

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper

/** What the queue knows of an uploaded item. */
data class Recorded(val size: Long, val path: String)

/**
 * What has already been sent, and what went wrong with the rest.
 *
 * SQLite directly rather than Room: two tables and six statements do not need
 * an annotation processor, and the schema is easier to reason about written
 * out. The same reason the server keeps its SQL in the package that owns the
 * table.
 *
 * This survives sign-out on purpose. It is a record of what the server already
 * holds, and throwing it away means re-uploading a camera roll.
 */
class BackupQueue(context: Context) {

    private val helper = object : SQLiteOpenHelper(context.applicationContext, "backup.db", null, 2) {
        override fun onCreate(db: SQLiteDatabase) {
            db.execSQL(
                """
                CREATE TABLE uploaded (
                    media_id INTEGER PRIMARY KEY,
                    size INTEGER NOT NULL,
                    path TEXT NOT NULL,
                    uploaded_at INTEGER NOT NULL
                )
                """.trimIndent()
            )
            db.execSQL(
                """
                CREATE TABLE attempt (
                    media_id INTEGER PRIMARY KEY,
                    session TEXT,
                    failures INTEGER NOT NULL DEFAULT 0,
                    last_error TEXT
                )
                """.trimIndent()
            )
        }

        override fun onUpgrade(db: SQLiteDatabase, old: Int, new: Int) {
            // Version 1 also counted outages against the photo, and the two cannot be told apart.
            if (old < 2) db.execSQL("UPDATE attempt SET failures = 0")
        }
    }

    private val db: SQLiteDatabase get() = helper.writableDatabase

    /**
     * Whether this item is already on the server.
     *
     * Keyed on size as well as id: an id can be reused by the provider after a
     * delete, and a row whose size no longer matches is not the file that was
     * uploaded under it.
     */
    fun isUploaded(mediaId: Long, size: Long): Boolean =
        db.rawQuery(
            "SELECT 1 FROM uploaded WHERE media_id = ? AND size = ?",
            arrayOf(mediaId.toString(), size.toString()),
        ).use { it.moveToFirst() }

    /** Where every uploaded item went, by media id. */
    fun recorded(): Map<Long, Recorded> =
        db.rawQuery("SELECT media_id, size, path FROM uploaded", null).use {
            buildMap { while (it.moveToNext()) put(it.getLong(0), Recorded(it.getLong(1), it.getString(2))) }
        }

    /** Follows a file the server moved. It stays uploaded, also when [new] is empty for "not found". */
    fun setPath(old: String, new: String) {
        db.update("uploaded", ContentValues().apply { put("path", new) }, "path = ?", arrayOf(old))
    }

    fun markUploaded(mediaId: Long, size: Long, path: String) {
        db.insertWithOnConflict(
            "uploaded",
            null,
            ContentValues().apply {
                put("media_id", mediaId)
                put("size", size)
                put("path", path)
                put("uploaded_at", System.currentTimeMillis())
            },
            SQLiteDatabase.CONFLICT_REPLACE,
        )
        db.delete("attempt", "media_id = ?", arrayOf(mediaId.toString()))
    }

    /** The upload session left over from an interrupted attempt, if any. */
    fun session(mediaId: Long): String? =
        db.rawQuery("SELECT session FROM attempt WHERE media_id = ?", arrayOf(mediaId.toString()))
            .use { if (it.moveToFirst()) it.getString(0) else null }

    fun setSession(mediaId: Long, session: String) {
        db.execSQL(
            """
            INSERT INTO attempt (media_id, session, failures) VALUES (?, ?, 0)
            ON CONFLICT(media_id) DO UPDATE SET session = excluded.session
            """.trimIndent(),
            arrayOf(mediaId, session),
        )
    }

    fun recordFailure(mediaId: Long, error: String) {
        db.execSQL(
            """
            INSERT INTO attempt (media_id, failures, last_error) VALUES (?, 1, ?)
            ON CONFLICT(media_id) DO UPDATE SET
                failures = attempt.failures + 1,
                last_error = excluded.last_error
            """.trimIndent(),
            arrayOf(mediaId, error),
        )
    }

    fun forgetFailures() = db.execSQL("UPDATE attempt SET failures = 0")

    fun failures(mediaId: Long): Int =
        db.rawQuery("SELECT failures FROM attempt WHERE media_id = ?", arrayOf(mediaId.toString()))
            .use { if (it.moveToFirst()) it.getInt(0) else 0 }

    /**
     * Items that failed too often to keep retrying every run, with the reason.
     *
     * They are shown rather than hidden: a photo the server will never accept
     * is a thing the user needs told, and a backup that quietly skips files is
     * the failure this whole product refuses elsewhere.
     */
    fun stuck(limit: Int = 20): List<Pair<Long, String>> =
        db.rawQuery(
            "SELECT media_id, last_error FROM attempt WHERE failures >= ? ORDER BY failures DESC LIMIT ?",
            arrayOf(MAX_ATTEMPTS.toString(), limit.toString()),
        ).use {
            val out = mutableListOf<Pair<Long, String>>()
            while (it.moveToNext()) out += it.getLong(0) to it.getString(1).orEmpty()
            out
        }

    fun close() = helper.close()

    companion object {
        /**
         * After this many failures an item is left out of the run rather than
         * retried forever. A file the server refuses -- too large for a proxy,
         * a name it will not take -- otherwise sits at the head of every run
         * and the rest of the backup never happens. Same reasoning as the
         * server's hash backfill ending a pass that hashed nothing.
         */
        const val MAX_ATTEMPTS = 5
    }
}
