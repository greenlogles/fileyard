package xyz.lagoland.dormer

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import xyz.lagoland.dormer.sync.MountFailureAction
import xyz.lagoland.dormer.sync.runMountBatch
import java.util.concurrent.CancellationException

class MountWorkTest {
    @Test
    fun oneBrokenMountDoesNotPreventLaterMounts() {
        val visited = mutableListOf<Int>()
        val outcome = runMountBatch(
            mounts = listOf(1, 2, 3),
            run = { visited += it; if (it == 2) error("provider unavailable") },
            onFailure = { _, _ -> MountFailureAction.CONTINUE },
        )
        assertEquals(listOf(1, 2, 3), visited)
        assertEquals(2, outcome.completed)
        assertEquals(1, outcome.failed)
        assertFalse(outcome.retry)
    }

    @Test
    fun transientFailureRequestsRetryAfterOtherMountsRun() {
        val visited = mutableListOf<Int>()
        val outcome = runMountBatch(
            mounts = listOf(1, 2),
            run = { visited += it; if (it == 1) error("network lost") },
            onFailure = { _, _ -> MountFailureAction.RETRY },
        )
        assertEquals(listOf(1, 2), visited)
        assertTrue(outcome.retry)
        assertFalse(outcome.stopped)
    }

    @Test
    fun accountWideFailureStopsBeforeTouchingMoreMounts() {
        val visited = mutableListOf<Int>()
        val outcome = runMountBatch(
            mounts = listOf(1, 2, 3),
            run = { visited += it; error("signed out") },
            onFailure = { _, _ -> MountFailureAction.STOP },
        )
        assertEquals(listOf(1), visited)
        assertTrue(outcome.stopped)
    }

    @Test(expected = CancellationException::class)
    fun cancellationIsNeverDowngradedToAMountFailure() {
        runMountBatch(
            mounts = listOf(1, 2),
            run = { throw CancellationException("cancelled") },
            onFailure = { _, _ -> MountFailureAction.RETRY },
        )
    }
}
