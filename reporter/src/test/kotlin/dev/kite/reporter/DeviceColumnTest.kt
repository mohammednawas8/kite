package dev.kite.reporter

import dev.kite.verdict.TestVerdict
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.nio.file.Path

class DeviceColumnTest {
    private fun run(key: String, device: String?) = TestRun(
        key = key, name = key, instructions = "", platform = "android", appVersion = null, verdict = TestVerdict.PASSED,
        reasons = emptyList(), steps = emptyList(), checks = emptyList(), hooks = emptyList(), plan = "", startedAt = "",
        durationMillis = 0, modelCalls = 0, videoFiles = emptyList(), explanation = null, dir = "/r/$key", device = device,
    )

    @Test
    fun `the summary names each test's device only when the run used more than one`() {
        val two = Html.summary(Path.of("/r"), listOf(run("a", "emulator-5554"), run("b", "emulator-5556")))
        assertTrue(two.contains("<th>Device</th>") && two.contains("emulator-5556"))
        assertFalse(Html.summary(Path.of("/r"), listOf(run("a", "Pixel_8"), run("b", "Pixel_8"))).contains("Device"))
    }

    @Test
    fun `a test report names its device`() {
        assertTrue(Html.test(run("a", "emulator-5556")).contains("emulator-5556"))
    }
}
