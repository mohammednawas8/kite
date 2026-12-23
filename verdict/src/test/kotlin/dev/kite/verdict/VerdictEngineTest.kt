package dev.kite.verdict

import dev.kite.spec.CheckResult
import dev.kite.spec.Thresholds
import org.junit.Assert.assertEquals
import org.junit.Test

class VerdictEngineTest {
    private val engine = VerdictEngine(Thresholds(pass = 0.95, fail = 0.2))
    private val passedSteps = listOf(StepOutcome(1, StepVerdict.PASSED, 0.99, null))

    @Test
    fun `step scores map to pass, fail and uncertain`() {
        assertEquals(StepVerdict.PASSED, engine.judgeStep(0.95))
        assertEquals(StepVerdict.FAILED, engine.judgeStep(0.2))
        assertEquals(StepVerdict.UNCERTAIN, engine.judgeStep(0.6))
    }

    @Test
    fun `a failed backend check fails the test even when every step passed`() {
        val check = CheckResult("get-balance", passed = false, mismatches = listOf("available: expected 300, got 500"), actual = emptyMap())
        val result = engine.judgeTest(passedSteps, listOf(check), infraError = null, stopReason = null)
        assertEquals(TestVerdict.FAILED, result.verdict)
    }

    @Test
    fun `infrastructure errors are never reported as test failures`() {
        val result = engine.judgeTest(emptyList(), emptyList(), infraError = "Device: emulator offline", stopReason = null)
        assertEquals(TestVerdict.INFRA_ERROR, result.verdict)
    }

    @Test
    fun `an uncertain step fails the test`() {
        val steps = passedSteps + StepOutcome(2, StepVerdict.UNCERTAIN, 0.6, null)
        assertEquals(TestVerdict.FAILED, engine.judgeTest(steps, emptyList(), null, null).verdict)
    }

    @Test
    fun `all steps and checks passing passes the test`() {
        val check = CheckResult("get-balance", passed = true, mismatches = emptyList(), actual = emptyMap())
        assertEquals(TestVerdict.PASSED, engine.judgeTest(passedSteps, listOf(check), null, null).verdict)
    }
}
