package dev.kite.verdict

import dev.kite.spec.CheckResult
import dev.kite.spec.Thresholds

enum class StepVerdict { PASSED, FAILED, UNCERTAIN }

enum class TestVerdict { PASSED, FAILED, INFRA_ERROR }

data class StepOutcome(val index: Int, val verdict: StepVerdict, val probability: Double?, val note: String?)

data class FinalVerdict(val verdict: TestVerdict, val reasons: List<String>)

/**
 * Decides step and test results. The order is fixed: infrastructure problems first,
 * then backend checks (which no model can override), then step scores.
 */
class VerdictEngine(private val thresholds: Thresholds) {

    fun judgeStep(probability: Double): StepVerdict = when {
        probability >= thresholds.pass -> StepVerdict.PASSED
        probability <= thresholds.fail -> StepVerdict.FAILED
        else -> StepVerdict.UNCERTAIN
    }

    fun judgeTest(steps: List<StepOutcome>, checks: List<CheckResult>, infraError: String?, stopReason: String?): FinalVerdict {
        if (infraError != null) return FinalVerdict(TestVerdict.INFRA_ERROR, listOf(infraError))

        val reasons = mutableListOf<String>()
        checks.filterNot { it.passed }.forEach { reasons += "Check '${it.hook}' failed: ${it.mismatches.joinToString("; ")}" }
        steps.filter { it.verdict != StepVerdict.PASSED }.forEach { step ->
            val score = step.probability?.let { " (score %.2f)".format(it) }.orEmpty()
            reasons += "Step ${step.index} ${step.verdict.name.lowercase()}$score${step.note?.let { ": $it" }.orEmpty()}"
        }
        stopReason?.let { reasons += it }
        if (steps.isEmpty() && stopReason == null) reasons += "No steps ran"

        return FinalVerdict(if (reasons.isEmpty()) TestVerdict.PASSED else TestVerdict.FAILED, reasons)
    }
}
