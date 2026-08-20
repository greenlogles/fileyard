package xyz.lagoland.dormer

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import xyz.lagoland.dormer.net.Change
import xyz.lagoland.dormer.net.ChangeFeed
import xyz.lagoland.dormer.sync.JournalPull
import xyz.lagoland.dormer.sync.SyncOutcome
import xyz.lagoland.dormer.sync.relativeMountPath

class JournalPullTest {
    @Test
    fun pagesAndSavesEachCursorAfterApplyingItsChanges() {
        val fetched = mutableListOf<Long>()
        val applied = mutableListOf<Long>()
        val saved = mutableListOf<Long>()
        val pages = mapOf(
            4L to feed(change(5), cursor = 5, more = true),
            5L to feed(change(6), cursor = 6, more = false),
        )
        val result = JournalPull(
            fetch = { fetched += it; pages.getValue(it) },
            apply = { applied += it.seq; SyncOutcome(1, 0) },
            saveCursor = { saved += it },
        ).run(4)

        assertFalse(result.resyncRequired)
        assertEquals(listOf(4L, 5L), fetched)
        assertEquals(listOf(5L, 6L), applied)
        assertEquals(listOf(5L, 6L), saved)
        assertEquals(SyncOutcome(2, 0), result.outcome)
    }

    @Test
    fun interruptionDoesNotAdvancePastAnUnappliedPage() {
        val saved = mutableListOf<Long>()
        try {
            JournalPull(
                fetch = { feed(change(8), change(9), cursor = 9, more = false) },
                apply = { if (it.seq == 9L) error("storage disappeared") else SyncOutcome(1, 0) },
                saveCursor = { saved += it },
            ).run(7)
            throw AssertionError("injected failure was ignored")
        } catch (e: IllegalStateException) {
            assertEquals("storage disappeared", e.message)
        }
        assertTrue("cursor advanced despite a partial page: $saved", saved.isEmpty())
    }

    @Test
    fun staleCursorRequestsAFullReconciliationWithoutSavingServerCursor() {
        val saved = mutableListOf<Long>()
        val result = JournalPull(
            fetch = { ChangeFeed(emptyList(), cursor = 20, more = false, resyncRequired = true) },
            apply = { error("no changes should be applied") },
            saveCursor = { saved += it },
        ).run(2)

        assertTrue(result.resyncRequired)
        assertTrue(saved.isEmpty())
    }

    @Test
    fun deliversCreateUpdateDeleteAndRenameInJournalOrder() {
        val kinds = mutableListOf<String>()
        val changes = listOf(
            change(1).copy(kind = "create"),
            change(2).copy(kind = "update"),
            change(3).copy(kind = "delete"),
            change(4).copy(kind = "rename", oldPath = "Notes/old.md"),
        )
        JournalPull(
            fetch = { ChangeFeed(changes, cursor = 4, more = false, resyncRequired = false) },
            apply = { kinds += it.kind; SyncOutcome(1, 0) },
            saveCursor = {},
        ).run(0)

        assertEquals(listOf("create", "update", "delete", "rename"), kinds)
    }

    @Test
    fun restartedPullResumesFromTheLastDurableCursor() {
        var durableCursor = 10L
        val starts = mutableListOf<Long>()
        fun runOnce(next: Long) = JournalPull(
            fetch = { since ->
                starts += since
                feed(change(next), cursor = next, more = false)
            },
            apply = { SyncOutcome(1, 0) },
            saveCursor = { durableCursor = it },
        ).run(durableCursor)

        runOnce(11)
        runOnce(12)

        assertEquals(listOf(10L, 11L), starts)
        assertEquals(12L, durableCursor)
    }

    @Test
    fun mountPrefixIncludesOnlyDescendants() {
        assertEquals("daily/note.md", relativeMountPath("Notes", "Notes/daily/note.md"))
        assertEquals("note.md", relativeMountPath("", "note.md"))
        assertEquals(null, relativeMountPath("Notes", "Notes"))
        assertEquals(null, relativeMountPath("Notes", "Notes-old/note.md"))
        assertEquals(null, relativeMountPath("Notes", "Elsewhere/note.md"))
    }

    private fun change(seq: Long) = Change(seq, "id-$seq", "Notes/$seq.md", "update", "", false, seq, "", "e$seq")
    private fun feed(vararg changes: Change, cursor: Long, more: Boolean) =
        ChangeFeed(changes.toList(), cursor, more, resyncRequired = false)
}
