package dev.kite.reporter

import dev.kite.executor.StepResult
import dev.kite.verdict.StepVerdict
import dev.kite.verdict.TestVerdict
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.nio.file.Files
import java.nio.file.Path

class FailedInstructionTest {
    private val instructions = """
        # Test:
        - **Home Screen**: Verify Home screen is displayed, tap Get Paid button on the bottom tab bar
        - **Enter Request Amount**: Enter "500" in the Amount to request field by tapping the on-screen keypad keys 5, 0, 0 one at a time
        - **Proceed to Confirmation**: Tap the arrow right button at the bottom right of the screen
        - **Confirm Request**: Tap Confirm & request button
        - **Request Success**: Verify Request sent! screen is displayed showing Total, AED 500
    """.trimIndent()

    private fun step(index: Int, goal: String, expected: String, verdict: StepVerdict) =
        StepResult(index, goal, expected, null, emptyList(), verdict, 0.5, "jev", null, 0, null, null, null, 1000, null)

    private fun run(vararg steps: StepResult, dir: Path) = TestRun(
        "k", "Personal Request Composer", instructions, "android", "local",
        if (steps.all { it.verdict == StepVerdict.PASSED }) TestVerdict.PASSED else TestVerdict.FAILED,
        emptyList(), steps.toList(), emptyList(), emptyList(), "saved plan", "2026-12-19T00:00:00Z", 1000, 0, emptyList(), null, dir.toString(),
    )

    @Test
    fun `the instruction line of the failed step is a red link to that step`() {
        val dir = Files.createTempDirectory("kite-report")
        val html = Html.test(run(
            step(10, "Enter 500 in the Amount to request field by tapping keys 5, 0, 0 on the on-screen keypad.", "The amount field displays 500 AED.", StepVerdict.PASSED),
            step(11, "Tap the arrow right button at the bottom right of the screen.", "Confirmation screen is displayed showing request details and a Confirm & request button.", StepVerdict.FAILED),
            dir = dir,
        ))
        val link = Regex("<a class=failpart href='#step-11'[^>]*>([^<]*)</a>").findAll(html).map { it.groupValues[1] }.toList()
        assertEquals("only the matching line is marked: $link", 1, link.size)
        assertTrue(link.single().contains("Proceed to Confirmation"))
        assertTrue("the step row is the link's target", html.contains("<tr id='step-11' class=failed-step>"))
        System.getProperty("kite.sampleReport")?.let { Files.writeString(Path.of(it), html) }
    }

    @Test
    fun `a passing run highlights nothing`() {
        val html = Html.test(run(step(1, "Tap Confirm & request button", "Request sent", StepVerdict.PASSED), dir = Files.createTempDirectory("kite-report")))
        assertFalse(html.contains("class=failpart"))
    }

    @Test
    fun `a minor issue is an orange warning on a passing step and a major one marks the failed step`() {
        val warned = step(6, "Tap Get Paid", "Get Paid screen with Request from section", StepVerdict.PASSED).copy(warnings = listOf("No 'Request from' heading."))
        val failed = step(7, "Tap Confirm & request button", "Request sent", StepVerdict.FAILED).copy(note = "stuck: the same screen appeared 3 times")
        val html = Html.test(run(warned, failed, dir = Files.createTempDirectory("kite-report")))
        assertTrue(html.contains("<div class=minor role=note><b>&#9888; Minor:</b> No &#39;Request from&#39; heading.</div>") || html.contains("Minor:</b> No 'Request from' heading."))
        assertTrue(html.contains("<span class='badge WARN'>&#9888; 1 minor issue</span>"))
        assertTrue(html.contains("<div class=major><b>Major:</b> stuck: the same screen appeared 3 times</div>"))
    }
}
