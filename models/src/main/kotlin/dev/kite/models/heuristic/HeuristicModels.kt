package dev.kite.models.heuristic

import dev.kite.driver.Action
import dev.kite.driver.Direction
import dev.kite.driver.Element
import dev.kite.driver.Role
import dev.kite.driver.Screen
import dev.kite.models.Decision
import dev.kite.models.DecisionModel
import dev.kite.models.DecisionRequest
import dev.kite.models.Explainer
import dev.kite.models.FailureContext
import dev.kite.models.PlannerModel
import dev.kite.models.ScoreRequest
import dev.kite.models.StepScore
import dev.kite.models.StepScorer
import dev.kite.spec.PlanStep

/**
 * Word-matching models that need no API key. Good enough for dry runs, demos and tests of the pipeline;
 * not a substitute for a real model on a real app.
 */
class HeuristicModels : PlannerModel, DecisionModel, StepScorer, Explainer {
    override val id = "heuristic"
    override val costly = false

    override fun plan(testName: String, instructions: String, knownVariables: Set<String>): List<PlanStep> =
        instructions.split('\n')
            .flatMap { line -> line.split(Regex("""(?<=[.!?])\s+""")) }
            .map { it.trim().trimEnd('.') }
            .filter { it.isNotBlank() }
            .mapIndexed { i, sentence ->
                val verify = VERIFY.find(sentence)
                PlanStep(
                    index = i + 1,
                    goal = sentence,
                    expectedOutcome = verify?.groupValues?.get(1)?.trim() ?: "$SCREEN_CHANGES after: $sentence",
                    inputText = inputTextIn(sentence),
                )
            }

    override fun decide(request: DecisionRequest): Decision {
        val screen = request.screen
        val goalWords = words(request.step.goal)
        val input = request.inputText

        // 1. Type the step's text into the best-matching field that doesn't have it yet.
        if (input != null) {
            val field = screen.elements.filter { it.editable && it.visible }
                .maxByOrNull { overlap(goalWords, it) }
            if (field != null && field.text != input && request.history.none { it.startsWith("type") }) {
                return Decision(Action.TypeText(field.ref, input), false, 0.9, "type into ${field.testId ?: field.text}", id)
            }
        }

        // 2. Verification steps with nothing to tap are done when the expected text is visible.
        val tappable = screen.elements.filter { it.visible && it.enabled && it.role in TAPPABLE }
            .filterNot { e -> request.history.any { h -> h.contains(e.ref.value) } }
        val best = tappable.maxByOrNull { overlap(goalWords, it) }
        val bestScore = best?.let { overlap(goalWords, it) } ?: 0
        if (bestScore > 0) return Decision(Action.Tap(best!!.ref), false, 0.6 + 0.1 * bestScore.coerceAtMost(3), "tap ${best.text}", id)
        if (expectedVisible(request.step.expectedOutcome, screen) >= 0.99) return Decision(null, true, 0.95, "expected text visible", id)

        // 3. After typing, submit with the screen's first button.
        if (request.history.any { it.startsWith("type") }) {
            tappable.firstOrNull { it.role == Role.BUTTON }?.let { return Decision(Action.Tap(it.ref), false, 0.55, "submit", id) }
        }
        return Decision(Action.Scroll(Direction.DOWN), false, 0.2, "nothing matched; scrolling", id)
    }

    override fun score(request: ScoreRequest): StepScore {
        val expected = request.step.expectedOutcome
        val probability = if (expected.startsWith(SCREEN_CHANGES)) {
            val before = request.before?.let(::staticSignature)
            if (before != null && before != staticSignature(request.after)) 0.97 else 0.1
        } else {
            val visible = expectedVisible(expected, request.after)
            when {
                visible >= 0.99 -> 0.97
                visible >= 0.5 -> 0.6
                else -> 0.05
            }
        }
        return StepScore(probability, null, id)
    }

    override fun explain(context: FailureContext): String = buildString {
        context.failedStepGoal?.let { append("The step \"$it\" did not reach \"${context.failedStepExpected}\". ") }
        if (context.checkFailures.isNotEmpty()) append("Backend checks failed: ${context.checkFailures.joinToString("; ")}. ")
        append("(Heuristic explanation; configure an LLM for a real analysis.)")
    }.trim()

    private fun expectedVisible(expected: String, screen: Screen): Double {
        val wanted = words(expected)
        if (wanted.isEmpty()) return 0.0
        val onScreen = screen.elements.filter { it.visible }.flatMap { words(it.text.orEmpty()) + words(it.testId.orEmpty()) }.toSet()
        return wanted.count { it in onScreen }.toDouble() / wanted.size
    }

    /** Screen fingerprint that ignores typed text, so typing alone doesn't count as "the screen changed". */
    private fun staticSignature(screen: Screen) =
        screen.elements.filter { it.visible && !it.editable }.map { "${it.role}|${it.testId}|${it.text}" }.sorted().joinToString("\n")

    private fun overlap(goal: Set<String>, e: Element) = (words(e.text.orEmpty()) + words(e.testId.orEmpty())).count { it in goal }

    private fun words(text: String): Set<String> =
        text.lowercase().replace(Regex("""\{\{[^}]*}}"""), " ").split(Regex("""[^a-z0-9]+"""))
            .filter { it.length > 1 && it !in STOPWORDS }.toSet()

    private fun inputTextIn(sentence: String): String? {
        Regex("""\{\{\s*[A-Za-z0-9_.-]+\s*}}""").find(sentence)?.let { return it.value }
        Regex(""""([^"]+)"""").find(sentence)?.let { return it.groupValues[1] }
        return null
    }

    private companion object {
        const val SCREEN_CHANGES = "The screen changes"
        val VERIFY = Regex("""^(?:check|verify|confirm|ensure)\s+(?:that\s+)?(.+)$""", RegexOption.IGNORE_CASE)
        val TAPPABLE = setOf(Role.BUTTON, Role.LINK, Role.TAB, Role.SWITCH, Role.CHECKBOX, Role.LIST)
        val STOPWORDS = setOf(
            "the", "a", "an", "and", "or", "to", "of", "on", "in", "with", "is", "are", "be", "that", "this",
            "tap", "press", "enter", "type", "fill", "check", "verify", "confirm", "screen", "shows", "show",
            "visible", "displayed", "into", "field", "button", "then", "it", "its", "for", "your",
        )
    }
}
