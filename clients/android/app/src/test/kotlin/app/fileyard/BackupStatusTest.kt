package app.fileyard

import androidx.work.Data
import androidx.work.WorkInfo.State
import app.fileyard.backup.BackupCoverage
import app.fileyard.backup.BackupRunner
import app.fileyard.backup.BackupStatus
import app.fileyard.backup.BackupStatus.Run
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class BackupStatusTest {
    private val idle = Run(State.ENQUEUED, Data.EMPTY)
    private val progress = BackupStatus.dataOf(BackupRunner.Progress(3, 120, "a.jpg", BackupCoverage(1203, 1320)))
    private val sending = BackupStatus.Sending(4, 120, "a.jpg", BackupCoverage(1203, 1320))

    @Test
    fun `a periodic run waiting its turn is not a backup under way`() {
        assertNull(BackupStatus.of(null, null))
        assertNull(BackupStatus.of(idle, null))
        for (s in State.entries.filter { it.isFinished }) assertNull(BackupStatus.of(idle, Run(s, progress)))
    }

    @Test
    fun `a requested run waits until it starts`() {
        assertEquals(BackupStatus.Waiting, BackupStatus.of(idle, Run(State.ENQUEUED, Data.EMPTY)))
        assertEquals(BackupStatus.Looking, BackupStatus.of(idle, Run(State.RUNNING, Data.EMPTY)))
    }

    @Test
    fun `progress shows whichever run it comes from`() {
        assertEquals(sending, BackupStatus.of(idle, Run(State.RUNNING, progress)))
        assertEquals(sending, BackupStatus.of(Run(State.RUNNING, progress), null))
        assertEquals(sending, BackupStatus.of(Run(State.RUNNING, progress), Run(State.ENQUEUED, Data.EMPTY)))
        assertEquals(sending, BackupStatus.of(Run(State.RUNNING, progress), Run(State.RUNNING, Data.EMPTY)))
    }

    @Test
    fun `rearranging is told apart from sending`() {
        val moving = Run(State.RUNNING, BackupStatus.dataOf(BackupRunner.Moving(3, 120)))
        assertEquals(BackupStatus.Moving(4, 120), BackupStatus.of(idle, moving))
    }
}
