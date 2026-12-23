package dev.kite.models

import dev.kite.spec.Thresholds

/**
 * The single entry point the rest of Kite uses for step decisions and scores.
 * The primary model (e.g. Jev) handles every step; the fallback (an LLM) is only asked when the
 * primary is unsure, out of its depth, or unavailable.
 */
class ModelRouter(
    private val primaryDecision: DecisionModel,
    private val primaryScorer: StepScorer,
    private val fallbackDecision: DecisionModel? = null,
    private val fallbackScorer: StepScorer? = null,
    private val thresholds: Thresholds,
    /** Decisions below this confidence are re-asked to the fallback. */
    private val escalateDecisionBelow: Double = 0.5,
) {
    /** [primaryNote] says what the primary model answered, or why it failed, when the fallback was used instead. */
    data class Routed<T>(val value: T, val escalated: Boolean, val primaryNote: String? = null)

    fun decide(request: DecisionRequest, budget: CallBudget): Routed<Decision> {
        val primary = runCatching { call(primaryDecision.costly, budget, "decide") { primaryDecision.decide(request) } }
        primary.exceptionOrNull()?.let { if (it is BudgetExceededException) throw it }
        val first = primary.getOrNull()
        val unsure = first == null || (first.confidence < escalateDecisionBelow && !first.done)
        if (!unsure) return Routed(first!!, escalated = false)
        val fallback = fallbackDecision ?: return Routed(first ?: throw primary.exceptionOrNull()!!, escalated = false)
        val second = call(fallback.costly, budget, "decide (escalated)") { fallback.decide(request) }
        return Routed(second, escalated = true)
    }

    fun score(request: ScoreRequest, budget: CallBudget): Routed<StepScore> {
        val primary = runCatching { call(primaryScorer.costly, budget, "score") { primaryScorer.score(request) } }
        primary.exceptionOrNull()?.let { if (it is BudgetExceededException) throw it }
        val first = primary.getOrNull()
        val inBetween = first == null || (first.probability > thresholds.fail && first.probability < thresholds.pass)
        if (!inBetween) return Routed(describeMinorIssues(first!!, request, budget), escalated = false)
        val fallback = fallbackScorer ?: return Routed(first ?: throw primary.exceptionOrNull()!!, escalated = false)
        val second = call(fallback.costly, budget, "score (escalated)") { fallback.score(request) }
        val note = first?.let { "${it.model} scored %.2f, between the thresholds".format(it.probability) }
            ?: "${primaryScorer.id} failed: ${primary.exceptionOrNull()?.message ?: "unknown error"}"
        return Routed(second, escalated = true, primaryNote = note)
    }

    /**
     * A typed scorer can tell that a passing step has a minor issue but not say what it is. Ask the fallback for the
     * wording only: the verdict stays the primary's. If the fallback can't answer, the generic note is kept.
     */
    private fun describeMinorIssues(score: StepScore, request: ScoreRequest, budget: CallBudget): StepScore {
        val fallback = fallbackScorer ?: return score
        if (score.minorIssues.isEmpty() || score.probability < thresholds.pass) return score
        val described = runCatching { call(fallback.costly, budget, "describe minor issue") { fallback.score(request) } }.getOrNull()
        return described?.minorIssues?.takeIf { it.isNotEmpty() }?.let { score.copy(minorIssues = it) } ?: score
    }

    /**
     * The primary scorer's own answer with no escalation, or null when that scorer costs money or fails.
     * For asking "is the outcome already on screen?" before spending an LLM call on choosing an action.
     */
    fun scoreIfCheap(request: ScoreRequest): StepScore? =
        if (primaryScorer.costly) null else runCatching { primaryScorer.score(request) }.getOrNull()

    private inline fun <T> call(costly: Boolean, budget: CallBudget, what: String, block: () -> T): T {
        if (costly) budget.consume(what)
        return block()
    }
}
