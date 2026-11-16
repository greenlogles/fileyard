package app.fileyard

import app.fileyard.net.Entry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class EntrySortTest {

    private fun e(name: String, size: Long = 0, mod: String = "2026-01-01T00:00:00Z", dir: Boolean = false) =
        Entry(name, name, size, mod, dir, "", "", "", false)

    private val folder = listOf(
        e("IMG_10.jpg", size = 300, mod = "2026-03-01T00:00:05Z"),
        e("img_2.jpg", size = 100, mod = "2026-03-01T00:00:05.5Z"),
        e("Zeta", dir = true),
        e("b.txt", size = 200, mod = "2025-12-31T23:00:00-02:00"),
        e("alpha", dir = true),
    )

    private fun names(by: SortBy, desc: Boolean) = sortEntries(folder, by, desc).map { it.name }

    @Test
    fun `names sort naturally and case-insensitively, folders first`() {
        assertEquals(listOf("alpha", "Zeta", "b.txt", "img_2.jpg", "IMG_10.jpg"), names(SortBy.NAME, false))
    }

    @Test
    fun `descending reverses files and folders but keeps folders first`() {
        assertEquals(listOf("Zeta", "alpha", "IMG_10.jpg", "img_2.jpg", "b.txt"), names(SortBy.NAME, true))
    }

    @Test
    fun `size orders by bytes`() {
        assertEquals(listOf("alpha", "Zeta", "img_2.jpg", "b.txt", "IMG_10.jpg"), names(SortBy.SIZE, false))
    }

    @Test
    fun `modified compares instants, not strings`() {
        // As text "…05.5Z" sorts before "…05Z"; as time it is later. The
        // offset timestamp is 2026-01-01T01:00Z, which is earliest of the three.
        assertEquals(listOf("alpha", "Zeta", "b.txt", "IMG_10.jpg", "img_2.jpg"), names(SortBy.MODIFIED, false))
    }

    @Test
    fun `natural compare treats digit runs as numbers`() {
        assertTrue(naturalCompare("file2", "file10") < 0)
        assertTrue(naturalCompare("file010", "file9") > 0)
        assertEquals(0, naturalCompare("A1", "a1"))
    }
}
