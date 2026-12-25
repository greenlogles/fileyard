package app.fileyard

import app.fileyard.backup.BackupLayout
import app.fileyard.backup.DateFolders
import app.fileyard.backup.Misplaced
import app.fileyard.backup.Placement
import app.fileyard.backup.Recorded
import app.fileyard.backup.misplaced
import org.junit.Assert.assertEquals
import org.junit.Test
import java.time.ZoneId

class BackupLayoutTest {
    // 2026-01-01T04:30Z is still New Year's Eve in New York, and that is
    // the evening the photograph belongs to.
    private val newYear = 1767241800000L
    private val newYork = ZoneId.of("America/New_York")

    private fun folder(phoneFolders: Boolean, dates: DateFolders, path: String = "Pictures/Telegram/", root: String = "Camera") =
        BackupLayout(phoneFolders, dates).folder(root, path, newYear, newYork)

    @Test
    fun `date folders follow the local date`() {
        assertEquals("Camera", folder(false, DateFolders.NONE))
        assertEquals("Camera/2025", folder(false, DateFolders.YEAR))
        assertEquals("Camera/2025/12", folder(false, DateFolders.YEAR_MONTH))
        assertEquals("Camera/2025-12", folder(false, DateFolders.MONTH))
        assertEquals("Camera/2025/12/31", folder(false, DateFolders.DAY))
        assertEquals("Camera/2026/01", BackupLayout.ORIGINAL.folder("Camera", "", newYear, ZoneId.of("UTC")))
    }

    @Test
    fun `phone folders of the same name stay apart`() {
        assertEquals("Camera/Pictures/Telegram/2025/12", folder(true, DateFolders.YEAR_MONTH))
        assertEquals("Camera/Movies/Telegram/2025/12", folder(true, DateFolders.YEAR_MONTH, "Movies/Telegram/"))
        assertEquals("Camera/Movies/Telegram", folder(true, DateFolders.NONE, "Movies/Telegram/"))
        assertEquals("Camera/2025/12", folder(true, DateFolders.YEAR_MONTH, ""))
    }

    @Test
    fun `a blank backup folder falls back to Camera`() {
        assertEquals("Camera/2025", folder(false, DateFolders.YEAR, root = ""))
        assertEquals("Photos/Phone/2025", folder(false, DateFolders.YEAR, root = "/Photos/Phone/"))
    }

    @Test
    fun `only recorded files in another folder are misplaced`() {
        val recorded = mapOf(
            1L to Recorded(10, "C/2026/a.jpg"),
            2L to Recorded(20, "C/Download/b (2).jpg"),
            3L to Recorded(30, "C/2026/c.jpg"),
            4L to Recorded(40, ""),
        )
        val items = listOf(
            Placement(1, 10, "C/Download", "a.jpg"),
            Placement(2, 20, "C/Download", "b.jpg"), // in its folder, under a numbered name
            Placement(3, 99, "C/Download", "a.jpg"), // its id was reused by another file
            Placement(4, 40, "C/Download", "a.jpg"), // known to be gone
            Placement(5, 50, "C/Download", "a.jpg"), // never sent
        )
        assertEquals(listOf(Misplaced("C/2026/a.jpg", 10, "C/Download", "a.jpg")), misplaced(items, recorded))
    }

    @Test
    fun `a file two items share is moved once, and not away from either`() {
        val shared = mapOf(1L to Recorded(10, "C/2026/a.jpg"), 2L to Recorded(10, "C/2026/a.jpg"))
        val items = listOf(Placement(1, 10, "C/Download", "a.jpg"), Placement(2, 10, "C/Telegram", "a.jpg"))
        assertEquals(listOf(Misplaced("C/2026/a.jpg", 10, "C/Download", "a.jpg")), misplaced(items, shared))

        val moved = mapOf(1L to Recorded(10, "C/Download/a.jpg"), 2L to Recorded(10, "C/Download/a.jpg"))
        assertEquals(emptyList<Misplaced>(), misplaced(items, moved))
    }
}
