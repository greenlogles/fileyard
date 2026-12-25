package app.fileyard.backup

import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/**
 * The dated folders backed-up media is sorted into, by the local date: a photo
 * taken at 11pm belongs to that evening and not to the next day in UTC.
 */
enum class DateFolders(val label: String, pattern: String?) {
    NONE("No date folders", null),
    YEAR("Year", "yyyy"),
    YEAR_MONTH("Year, then month", "yyyy/MM"),
    MONTH("Month", "yyyy-MM"),
    DAY("Year, month, then day", "yyyy/MM/dd");

    private val format = pattern?.let(DateTimeFormatter::ofPattern)

    /** Empty for [NONE]. */
    fun folder(takenAt: Long, zone: ZoneId): String =
        format?.format(Instant.ofEpochMilli(takenAt).atZone(zone)).orEmpty()
}

/**
 * How backed-up media is arranged under the backup folder.
 *
 * [phoneFolders] repeats the phone's whole path (`Pictures/Telegram`), not just
 * its last part: `Pictures/Telegram` and `Movies/Telegram` are two folders. A
 * name lengthened only when it clashes would change under files already sent as
 * soon as a second one appeared.
 */
data class BackupLayout(val phoneFolders: Boolean, val dates: DateFolders) {

    /** The folder [item] belongs in, e.g. `Camera/Pictures/Telegram/2026/08`. */
    fun folder(root: String, item: MediaItem, zone: ZoneId = ZoneId.systemDefault()): String =
        folder(root, item.folder.path, item.takenAt, zone)

    fun folder(root: String, phonePath: String, takenAt: Long, zone: ZoneId): String = buildList {
        add(root.trim('/').ifEmpty { "Camera" })
        if (phoneFolders) phonePath.split('/').filter { it.isNotEmpty() }.forEach { add(Naming.sanitize(it)) }
        dates.folder(takenAt, zone).takeIf { it.isNotEmpty() }?.let(::add)
    }.joinToString("/")

    companion object {
        /** The only arrangement before there was a choice. */
        val ORIGINAL = BackupLayout(phoneFolders = false, DateFolders.YEAR_MONTH)
        val DEFAULT = BackupLayout(phoneFolders = true, DateFolders.YEAR_MONTH)

        val ALL = listOf(true, false).flatMap { p -> DateFolders.entries.map { BackupLayout(p, it) } }
    }
}
