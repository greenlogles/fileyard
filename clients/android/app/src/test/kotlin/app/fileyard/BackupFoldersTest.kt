package app.fileyard

import app.fileyard.backup.DeviceFolder
import app.fileyard.backup.FolderRef
import app.fileyard.backup.foldersOf
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class BackupFoldersTest {
    private val camera = FolderRef("1", "DCIM/Camera/")
    private val telegram = FolderRef("2", "Pictures/Telegram/")

    @Test
    fun `no choice backs up every folder`() {
        assertTrue(camera.isChosen(null))
        assertTrue(telegram.isChosen(null))
    }

    @Test
    fun `a choice backs up only what was ticked`() {
        val chosen = setOf("1")
        assertTrue(camera.isChosen(chosen))
        assertFalse(telegram.isChosen(chosen))
        assertFalse(camera.isChosen(emptySet()))
    }

    @Test
    fun `folders are grouped and the fullest comes first`() {
        val refs = listOf(telegram, camera, camera, FolderRef("", ""))
        assertEquals(
            listOf(
                DeviceFolder("1", "Camera", "DCIM/Camera/", 2),
                DeviceFolder("", "Storage root", "", 1),
                DeviceFolder("2", "Telegram", "Pictures/Telegram/", 1),
            ),
            foldersOf(refs),
        )
    }
}
