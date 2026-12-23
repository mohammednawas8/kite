package dev.kite.executor

import dev.kite.driver.Action
import dev.kite.driver.ActionResult
import dev.kite.driver.Screen
import dev.kite.driver.Session
import dev.kite.models.CallBudget
import dev.kite.models.DecisionRequest
import dev.kite.models.ModelRouter
import dev.kite.models.ScoreRequest
import dev.kite.recorder.ActionLogEntry
import dev.kite.recorder.RunRecorder
import dev.kite.spec.Limits
import dev.kite.spec.Plan
import dev.kite.spec.PlanStep
import dev.kite.spec.Variables
import dev.kite.verdict.StepVerdict
import dev.kite.verdict.VerdictEngine
import java.time.Instant

data class ActionRecord(
    val description: String,
    val result: String,
    val model: String?,
    val confidence: Double?,
    val escalated: Boolean,
    val reasoning: String?,
)

data class StepResult(
    val index: Int,
    val goal: String,
    val expectedOutcome: String,
    val inputText: String?,
    val actions: List<ActionRecord>,
    val verdict: StepVerdict,
    val probability: Double?,
    val scoredBy: String?,
    val scoreReasoning: String?,
    val escalations: Int,
    val beforeScreenshot: String?,
    val afterScreenshot: String?,
    val videoOffsetSeconds: Double?,
    val durationMillis: Long,
    val note: String?,
    /** Minor issues found on a step that still passed; shown as orange warnings. */
    val warnings: List<String> = emptyList(),
)

data class ExecutionResult(
    val steps: List<StepResult>,
    /** Why execution stopped early (failed step, timeout, budget), or null if every step ran. */
    val stopReason: String?,
    val lastScreen: Screen?,
)

/**
 * Runs a plan's steps against a device. For each step it loops: read the screen, ask the router
 * for an action, perform it, score the result, until the step passes, fails or runs out of actions.
 */
class Executor(
    private val router: ModelRouter,
    private val verdicts: VerdictEngine,
    private val limits: Limits,
    private val clock: () -> Instant = Instant::now,
) {

    fun execute(
        testName: String,
        plan: Plan,
        session: Session,
        variables: Variables,
        recorder: RunRecorder,
        budget: CallBudget,
        deadline: Instant,
    ): ExecutionResult {
        val results = mutableListOf<StepResult>()
        var lastScreen: Screen? = null

        for (step in plan.steps) {
            if (results.size >= limits.maxStepsPerTest) {
                return ExecutionResult(results, "Stopped: more than ${limits.maxStepsPerTest} steps", lastScreen)
            }
            if (clock().isAfter(deadline)) return ExecutionResult(results, "Timed out before step ${step.index}", lastScreen)

            val result = runStep(testName, step, session, variables, recorder, budget, deadline)
            results += result.step
            lastScreen = result.lastScreen
            if (result.step.verdict != StepVerdict.PASSED) {
                return ExecutionResult(results, "Stopped after step ${step.index}", lastScreen)
            }
        }
        return ExecutionResult(results, null, lastScreen)
    }

    private data class StepRun(val step: StepResult, val lastScreen: Screen)

    private fun runStep(
        testName: String,
        step: PlanStep,
        session: Session,
        variables: Variables,
        recorder: RunRecorder,
        budget: CallBudget,
        deadline: Instant,
    ): StepRun {
        val started = clock()
        val inputText = step.inputText?.let(variables::interpolate)
        val goal = variables.interpolate(step.goal)
        val resolvedStep = step.copy(goal = goal, expectedOutcome = variables.interpolate(step.expectedOutcome), inputText = inputText)

        recorder.log("step ${step.index}: $goal | expect: ${resolvedStep.expectedOutcome}")
        runCatching { session.markLogs("Kite step ${step.index}: $goal") }
        val tag = "step ${step.index}"
        val before = recorder.timed("$tag read screen", { "${it.elements.size} elements" }) { session.readScreen() }
        val beforeShot = recorder.saveScreen(step.index, "before", before)
        val videoOffset = recorder.videoOffsetSeconds()

        val actions = mutableListOf<ActionRecord>()
        val history = mutableListOf<String>()
        val seen = mutableMapOf<String, Int>()
        // Distinct screens reached by this step's actions, oldest first. The scorer gets the ones between the step's
        // first screen and the current one, so an outcome spread over a scrolled list still counts.
        val reached = LinkedHashMap<String, Screen>()
        fun seenBefore(current: Screen) = reached.values.filter { it.signature() != current.signature() && it.signature() != before.signature() }.takeLast(MAX_SEEN_SCREENS)
        var current = before
        var verdict = StepVerdict.UNCERTAIN
        var probability: Double? = null
        var scoredBy: String? = null
        var scoreReasoning: String? = null
        var escalations = 0
        var note: String? = null
        var doneRejected = false
        var warnings = emptyList<String>()

        // A step that only checks something needs no action: ask the cheap scorer first and skip the LLM
        // when the outcome is already on screen. Steps that type text always need an action, so they skip this.
        if (inputText == null) {
            recorder.timed<dev.kite.models.StepScore?>("$tag pre-check", { it?.let { s -> "${s.model} scored %.2f".format(s.probability) } ?: "skipped" }) {
                router.scoreIfCheap(ScoreRequest(resolvedStep, before, before, emptyList(), testName))
            }
                ?.takeIf { verdicts.judgeStep(it.probability) == StepVerdict.PASSED }
                ?.let { verdict = StepVerdict.PASSED; probability = it.probability; scoredBy = it.model; scoreReasoning = it.reasoning; warnings = it.minorIssues }
        }

        loop@ for (attempt in 1..limits.maxActionsPerStep) {
            if (verdict == StepVerdict.PASSED) break // Already on screen before any action.
            if (clock().isAfter(deadline)) { note = "test timed out"; verdict = StepVerdict.FAILED; break }

            val decided = recorder.timed("$tag decide", { d -> "${d.value.model} -> ${if (d.value.done) "done" else d.value.action?.describe(current) ?: "no valid action"}${if (d.escalated) " [escalated]" else ""}" }) {
                router.decide(DecisionRequest(testName, resolvedStep, inputText, current, history.toList()), budget)
            }
            val decision = decided.value
            if (decided.escalated) escalations++

            if (decision.done) {
                val score = recorder.timed("$tag score", { sc -> "${sc.value.model} scored %.2f".format(sc.value.probability) + (if (sc.escalated) " [escalated: ${sc.primaryNote ?: "primary unsure"}]" else "") + (sc.value.reasoning?.let { r -> ": $r" } ?: "") }) {
                    router.score(ScoreRequest(resolvedStep, before, current, history.toList(), testName, seenBefore(current)), budget)
                }
                if (score.escalated) escalations++
                probability = score.value.probability; scoredBy = score.value.model; scoreReasoning = score.value.reasoning; warnings = score.value.minorIssues
                verdict = verdicts.judgeStep(score.value.probability)
                if (verdict != StepVerdict.PASSED && !doneRejected) {
                    // One second chance: a cheap model sometimes says "done" with a system sheet still covering the screen.
                    doneRejected = true
                    history += "you answered done, but a check found the expected outcome is not on screen yet; take another action"
                    continue@loop
                }
                if (verdict != StepVerdict.PASSED) note = "model said the step was done, but the score was %.2f".format(score.value.probability)
                break@loop
            }

            val action = decision.action
            if (action == null) {
                verdict = StepVerdict.FAILED
                note = "no valid action found on this screen"
                break@loop
            }

            val description = action.describe(current)
            val actionStarted = clock()
            val outcome = recorder.timed("$tag action: $description ->", { it::class.simpleName.orEmpty().lowercase() + ((it as? ActionResult.Failed)?.let { f -> ": ${f.reason}" } ?: "") }) { session.perform(action) }
            val resultText = when (outcome) {
                ActionResult.Done -> "done"
                is ActionResult.ElementNotFound -> "element not found"
                is ActionResult.Failed -> "failed: ${outcome.reason}"
            }
            actions += ActionRecord(description, resultText, decision.model, decision.confidence, decided.escalated, decision.reasoning)
            history += if (outcome == ActionResult.Done) description else "$description ($resultText)"
            recorder.logAction(
                ActionLogEntry(
                    step = step.index,
                    action = description,
                    elementKey = targetOf(action)?.let { current.find(it)?.stableKey },
                    text = (action as? Action.TypeText)?.text,
                    result = resultText,
                    model = decision.model,
                    confidence = decision.confidence,
                    escalated = decided.escalated,
                    at = actionStarted.toString(),
                    videoOffsetSeconds = recorder.videoOffsetSeconds(),
                    durationMillis = clock().toEpochMilli() - actionStarted.toEpochMilli(),
                ),
            )

            val after = recorder.timed("$tag read screen", { "${it.elements.size} elements" }) { session.readScreen() }
            current = after
            reached.putIfAbsent(after.signature(), after)
            // Score even when the action reported a failure: a "failed" type often did enter the text and move the app on.

            val score = recorder.timed("$tag score", { sc -> "${sc.value.model} scored %.2f".format(sc.value.probability) + (if (sc.escalated) " [escalated: ${sc.primaryNote ?: "primary unsure"}]" else "") + (sc.value.reasoning?.let { r -> ": $r" } ?: "") }) {
                router.score(ScoreRequest(resolvedStep, before, after, history.toList(), testName, seenBefore(after)), budget)
            }
            if (score.escalated) escalations++
            probability = score.value.probability; scoredBy = score.value.model; scoreReasoning = score.value.reasoning; warnings = score.value.minorIssues
            verdict = verdicts.judgeStep(score.value.probability)
            if (verdict == StepVerdict.PASSED) break@loop

            val times = seen.merge(after.signature(), 1, Int::plus)!!
            if (times >= STUCK_AFTER) {
                // Not an app freeze: nothing Kite did moved the app towards the expected outcome. A clear fail speaks for
                // itself (its score and reason); the note only explains why a step the check was unsure about stopped.
                if (verdict == StepVerdict.UNCERTAIN) {
                    note = "no progress: the screen stayed the same over $times actions; the last check scored %.2f, below the %.2f needed to pass"
                        .format(score.value.probability, verdicts.thresholds.pass)
                }
                verdict = StepVerdict.FAILED
                break@loop
            }
            if (attempt == limits.maxActionsPerStep) {
                note = "expected outcome not reached after ${limits.maxActionsPerStep} actions"
                if (verdict == StepVerdict.UNCERTAIN) verdict = StepVerdict.FAILED
            }
        }

        val afterShot = recorder.saveScreen(step.index, "after", current)
        recorder.log("$tag ${verdict.name}${probability?.let { " (%.2f)".format(it) }.orEmpty()}${note?.let { ": $it" }.orEmpty()} in ${clock().toEpochMilli() - started.toEpochMilli()} ms")
        if (verdict == StepVerdict.PASSED) warnings.forEach { recorder.log("$tag MINOR: $it") } else recorder.log("$tag MAJOR: ${note ?: scoreReasoning ?: "expected outcome not reached"}")
        return StepRun(
            StepResult(
                index = step.index,
                goal = goal,
                expectedOutcome = resolvedStep.expectedOutcome,
                inputText = inputText,
                actions = actions,
                verdict = verdict,
                probability = probability,
                scoredBy = scoredBy,
                scoreReasoning = scoreReasoning,
                escalations = escalations,
                beforeScreenshot = beforeShot,
                afterScreenshot = afterShot,
                videoOffsetSeconds = videoOffset,
                durationMillis = clock().toEpochMilli() - started.toEpochMilli(),
                note = note,
                // Only a passing step has "minor" issues; on a failed step the failure is what matters.
                warnings = if (verdict == StepVerdict.PASSED) warnings else emptyList(),
            ),
            current,
        )
    }

    private fun targetOf(action: Action) = when (action) {
        is Action.Tap -> action.target
        is Action.TypeText -> action.target
        else -> null
    }

    private companion object {
        const val STUCK_AFTER = 3

        // Enough for a long scrolled list; each screen adds up to 40 lines of text to the scoring prompt.
        const val MAX_SEEN_SCREENS = 6
    }
}
