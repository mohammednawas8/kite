package dev.kite.reporter

import dev.kite.verdict.TestVerdict
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.nio.file.Files
import java.nio.file.Path

class ReportMergeTest {
    @get:Rule val tmp = TemporaryFolder()

    /** Writes one test's report the way a runner does: <runner>/<timestamp>/<key>-android[-attemptN]/report.json. */
    private fun ran(runner: String, key: String, verdict: TestVerdict, startedAt: String, attempt: Int = 1, reason: String? = null): Path {
        val root = tmp.root.toPath().resolve(runner)
        val dir = root.resolve("20261221-100000").resolve("$key-android" + if (attempt > 1) "-attempt$attempt" else "")
        Reporter(null).write(TestRun(
            key = key, name = "Test $key", instructions = "", platform = "android", appVersion = "abc", verdict = verdict,
            reasons = listOfNotNull(reason), steps = emptyList(), checks = emptyList(), hooks = emptyList(), plan = "", startedAt = startedAt,
            durationMillis = 60_000, modelCalls = 3, videoFiles = emptyList(), explanation = null, dir = dir.toString(), attempt = attempt, device = "emulator-5554",
        ))
        Files.writeString(dir.resolve("video.mp4"), "video of $key on $runner")
        return root
    }

    @Test
    fun `reports from several runners become one summary, with the evidence copied along`() {
        val r1 = ran("runner-1", "login", TestVerdict.PASSED, "2026-12-21T10:00:00Z")
        val r2 = ran("runner-2", "cashout", TestVerdict.FAILED, "2026-12-21T10:00:05Z", reason = "Step 3 failed")
        val out = tmp.root.toPath().resolve("merged")

        val results = ReportMerge.merge(listOf(r1, r2), out, expected = mapOf("login" to "Test login", "cashout" to "Test cashout"), platform = "android")

        assertEquals(mapOf("cashout" to TestVerdict.FAILED, "login" to TestVerdict.PASSED), results.associate { it.key to it.verdict })
        assertTrue(Files.exists(out.resolve("index.html")) && Files.exists(out.resolve("summary.json")))
        assertEquals("video of cashout on runner-2", Files.readString(out.resolve("cashout-android/video.mp4")))
        assertTrue("the summary links to the copied report", Files.readString(out.resolve("index.html")).contains("cashout-android/report.html"))
    }

    @Test
    fun `a test that no runner finished is an infra error, never silently missing`() {
        val r1 = ran("runner-1", "login", TestVerdict.PASSED, "2026-12-21T10:00:00Z")
        val results = ReportMerge.merge(listOf(r1), tmp.root.toPath().resolve("merged"), expected = mapOf("login" to "Test login", "relogin" to "Test relogin"), platform = "android")
        val missing = results.single { it.key == "relogin" }
        assertEquals(TestVerdict.INFRA_ERROR, missing.verdict)
        assertTrue(missing.reasons.single().contains("No runner finished"))
    }

    @Test
    fun `a test given back by one runner and passed on another counts as passed, and both reports are kept`() {
        val r1 = ran("runner-1", "login", TestVerdict.INFRA_ERROR, "2026-12-21T10:00:00Z", reason = "Device: emulator went away")
        val r2 = ran("runner-2", "login", TestVerdict.PASSED, "2026-12-21T10:03:00Z")
        val out = tmp.root.toPath().resolve("merged")
        val results = ReportMerge.merge(listOf(r2, r1), out, expected = mapOf("login" to "Test login"), platform = "android")
        assertEquals("the latest run of a test is its result, whatever order the folders come in", TestVerdict.PASSED, results.single().verdict)
        assertEquals(2, Files.list(out).use { s -> s.filter { Files.exists(it.resolve("report.json")) }.count() })
    }
}
