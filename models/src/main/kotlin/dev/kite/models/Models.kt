package dev.kite.models

import dev.kite.driver.Action
import dev.kite.driver.Screen
import dev.kite.spec.PlanStep

/** Splits a test's instructions into steps. Called once per test, then the plan is cached. */
interface PlannerModel {
    val id: String
    /** Recorded in the plan as the model that made it. */
    val plannerId: String get() = id
    fun plan(testName: String, instructions: String, knownVariables: Set<String>): List<PlanStep>
}

/** Picks the next action for a step. */
interface DecisionModel {
    val id: String
    /** True when each call costs money (LLM); counted against the per-test call budget. */
    val costly: Boolean
    fun decide(request: DecisionRequest): Decision
}

/** Scores how likely it is that a step reached its expected outcome. */
interface StepScorer {
    val id: String
    val costly: Boolean
    fun score(request: ScoreRequest): StepScore
}

/** Explains a failure in plain language for the report. Never changes the verdict. */
interface Explainer {
    val id: String
    fun explain(context: FailureContext): String
}

data class DecisionRequest(
    val testName: String,
    val step: PlanStep,
    /** The step's input text with variables already filled in. */
    val inputText: String?,
    val screen: Screen,
    /** Actions already taken in this step, oldest first. */
    val history: List<String>,
)

data class Decision(
    /** The action to perform, or null when [done] is true. */
    val action: Action?,
    /** The model thinks the expected outcome is already on screen. */
    val done: Boolean,
    /** 0..1. Low confidence makes the router escalate. */
    val confidence: Double,
    val reasoning: String?,
    val model: String,
)

data class ScoreRequest(
    val step: PlanStep,
    val before: Screen?,
    val after: Screen,
    val actionsTaken: List<String>,
    /** What the whole test is about, so a scorer can tell a detail from the point of the test. */
    val testName: String? = null,
    /**
     * Distinct screens seen between [before] and [after] in this step, oldest first. An outcome can be spread over
     * several screens (a list that needs scrolling), and the first and last screen alone don't show all of it.
     */
    val seenDuringStep: List<Screen> = emptyList(),
) {
    /** Text of [seenDuringStep] for a prompt, or null when there is none. */
    fun renderSeenDuringStep(maxLinesPerScreen: Int = 40): String? =
        seenDuringStep.mapIndexedNotNull { i, screen ->
            screen.visibleText().take(maxLinesPerScreen).takeIf { it.isNotEmpty() }?.let { "Screen ${i + 1}: ${it.joinToString(" | ")}" }
        }.takeIf { it.isNotEmpty() }?.joinToString("\n")
}

data class StepScore(
    /** Probability (0..1) that the expected outcome was reached. */
    val probability: Double,
    val reasoning: String?,
    val model: String,
    /**
     * Minor issues: the step achieved its purpose, but something on screen differs from what was expected
     * (a label, copy, layout). They never fail a step; the report shows them as warnings.
     * A major issue is the purpose not being achieved, which shows as a low [probability].
     */
    val minorIssues: List<String> = emptyList(),
)

data class FailureContext(
    val testName: String,
    val instructions: String,
    val failedStepGoal: String?,
    val failedStepExpected: String?,
    val stepSummaries: List<String>,
    val checkFailures: List<String>,
    val lastScreen: String?,
    val lastScreenshot: ByteArray?,
)

class BudgetExceededException(message: String) : Exception(message)

/** Caps paid model calls per test so a stuck agent can't run up a bill. */
class CallBudget(val max: Int) {
    var used: Int = 0
        private set

    fun consume(what: String) {
        if (used >= max) throw BudgetExceededException("Model call budget of $max per test used up (at: $what)")
        used++
    }
}
