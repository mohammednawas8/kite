package dev.kite.runner

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test

class AndroidEmulatorsTest {
    @Test
    fun `ports skip emulators that are already running`() {
        val adb = "List of devices attached\nemulator-5554\tdevice\nemulator-5558\toffline\n"
        assertEquals(listOf(5556, 5560, 5562), freePorts(adb, 3))
    }

    @Test
    fun `command starts a read-only copy on the given port`() {
        assertEquals(
            listOf("/sdk/emulator", "-avd", "Pixel_8", "-read-only", "-port", "5556", "-no-snapshot-save", "-no-boot-anim", "-no-window", "-gpu", "swiftshader_indirect", "-noaudio", "-camera-back", "none"),
            emulatorCommand("/sdk/emulator", "Pixel_8", 5556, headless = true),
        )
        assertFalse("-no-window" in emulatorCommand("/sdk/emulator", "Pixel_8", 5556, headless = false))
    }

    @Test
    fun `a command that hangs is stopped at its timeout`() {
        val started = System.currentTimeMillis()
        runCommand(listOf("sleep", "20"), timeoutSeconds = 1)
        assertEquals(true, System.currentTimeMillis() - started < 5000)
    }

    @Test
    fun `a command's output is returned`() = assertEquals("hi\n", runCommand(listOf("echo", "hi"), timeoutSeconds = 5))
}
