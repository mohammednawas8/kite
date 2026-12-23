package dev.kite.models

import dev.kite.driver.Action
import dev.kite.driver.ElementRef
import dev.kite.driver.Screen
import dev.kite.spec.PlanStep
import dev.kite.spec.Thresholds
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class ModelRouterTest {
    private val step = PlanStep(1, "Tap Continue", "Home screen is shown")
    private val screen = Screen(emptyList(), null)
    private val thresholds = Thresholds(pass = 0.95, fail = 0.2)

    private class FixedDecision(override val id: String, private val confidence: Double, override val costly: Boolean) : DecisionModel {
        var calls = 0
        override fun decide(request: DecisionRequest): Decision {
            calls++
            return Decision(Action.Tap(ElementRef("@e1")), false, confidence, null, id)
        }
    }

    private class FixedScore(override val id: String, private val p: Double, override val costly: Boolean) : StepScorer {
        var calls = 0
        override fun score(request: ScoreRequest): StepScore { calls++; return StepScore(p, null, id) }
    }

    private fun request() = DecisionRequest("t", step, null, screen, emptyList())

    @Test
    fun `confident primary decisions are not escalated`() {
        val primary = FixedDecision("jev", 0.9, costly = false)
        val fallback = FixedDecision("llm", 0.9, costly = true)
        val router = ModelRouter(primary, FixedScore("jev", 0.99, false), fallback, null, thresholds)
        val routed = router.decide(request(), CallBudget(5))
        assertFalse(routed.escalated)
        assertEquals(0, fallback.calls)
    }

    @Test
    fun `unsure decisions escalate to the fallback and count against the budget`() {
        val fallback = FixedDecision("llm", 0.9, costly = true)
        val router = ModelRouter(FixedDecision("jev", 0.3, false), FixedScore("jev", 0.99, false), fallback, null, thresholds)
        val budget = CallBudget(5)
        val routed = router.decide(request(), budget)
        assertTrue(routed.escalated)
        assertEquals("llm", routed.value.model)
        assertEquals(1, budget.used)
    }

    @Test
    fun `scores between the thresholds escalate, clear scores do not`() {
        val fallback = FixedScore("llm", 0.99, true)
        val unsure = ModelRouter(FixedDecision("jev", 0.9, false), FixedScore("jev", 0.6, false), null, fallback, thresholds)
        assertTrue(unsure.score(ScoreRequest(step, null, screen, emptyList()), CallBudget(5)).escalated)
        val clear = ModelRouter(FixedDecision("jev", 0.9, false), FixedScore("jev", 0.05, false), null, fallback, thresholds)
        assertFalse(clear.score(ScoreRequest(step, null, screen, emptyList()), CallBudget(5)).escalated)
    }

    @Test
    fun `the budget stops paid calls`() {
        val router = ModelRouter(FixedDecision("llm", 0.9, true), FixedScore("llm", 0.99, true), thresholds = thresholds)
        val budget = CallBudget(1)
        router.decide(request(), budget)
        assertThrows(BudgetExceededException::class.java) { router.decide(request(), budget) }
    }

    @Test
    fun `jev scores the step and the llm scores when jev is unavailable`() {
        val req = ScoreRequest(step, screen, screen, emptyList())
        val llm = FixedScore("llm", 0.99, costly = true)
        val jev = dev.kite.models.jev.JevModels(object : dev.kite.models.jev.TypedDecisionClient {
            override fun choose(context: String, question: String, options: List<String>, image: ByteArray?) =
                dev.kite.models.jev.Choice(0, listOf(0.97, 0.03))
        })
        val scored = ModelRouter(FixedDecision("llm", 0.9, true), jev, fallbackScorer = llm, thresholds = thresholds).score(req, CallBudget(10))
        assertEquals("jev", scored.value.model); assertEquals(0.97, scored.value.probability, 1e-9); assertEquals(0, llm.calls)

        val stub = dev.kite.models.jev.JevModels(dev.kite.models.jev.JevHttpClient(null, null))
        val fellBack = ModelRouter(FixedDecision("llm", 0.9, true), stub, fallbackScorer = llm, thresholds = thresholds).score(req, CallBudget(10))
        assertEquals("llm", fellBack.value.model); assertTrue(fellBack.escalated)
    }

    @Test
    fun `the cheap pre-check uses only a free primary scorer and never escalates`() {
        val req = ScoreRequest(step, screen, screen, emptyList())
        val llm = FixedScore("llm", 0.99, costly = true)
        val unsure = FixedScore("jev", 0.5, costly = false)
        assertEquals(0.5, ModelRouter(FixedDecision("llm", 0.9, true), unsure, fallbackScorer = llm, thresholds = thresholds).scoreIfCheap(req)!!.probability, 1e-9)
        assertEquals("an in-between score is not escalated", 0, llm.calls)
        assertEquals(null, ModelRouter(FixedDecision("llm", 0.9, true), llm, thresholds = thresholds).scoreIfCheap(req))
    }

    private class Canned(override val id: String, private val score: StepScore, override val costly: Boolean) : StepScorer {
        var calls = 0
        override fun score(request: ScoreRequest): StepScore { calls++; return score }
    }

    @Test
    fun `jev marks a step that reached its purpose but is not an exact match as a minor issue`() {
        val client = object : dev.kite.models.jev.TypedDecisionClient {
            override fun choose(context: String, question: String, options: List<String>, image: ByteArray?) = error("not used")
            override fun yesNo(context: String, questions: List<String>, image: ByteArray?) = listOf(0.97, 0.1)
        }
        val score = dev.kite.models.jev.JevModels(client).score(ScoreRequest(step, screen, screen, emptyList()))
        assertEquals(0.97, score.probability, 1e-9)
        assertEquals(1, score.minorIssues.size)
    }

    @Test
    fun `a minor issue keeps the pass and the llm only supplies its wording`() {
        val req = ScoreRequest(step, screen, screen, emptyList())
        val jev = Canned("jev", StepScore(0.97, null, "jev", listOf("not an exact match")), costly = false)
        val llm = Canned("llm", StepScore(0.10, "looks wrong", "llm", listOf("The 'Request from' heading is missing.")), costly = true)
        val routed = ModelRouter(FixedDecision("llm", 0.9, true), jev, fallbackScorer = llm, thresholds = thresholds).score(req, CallBudget(10))
        assertEquals("the verdict stays the primary scorer's", 0.97, routed.value.probability, 1e-9)
        assertEquals(listOf("The 'Request from' heading is missing."), routed.value.minorIssues)
        assertFalse(routed.escalated)

        val clean = Canned("jev", StepScore(0.97, null, "jev"), costly = false)
        ModelRouter(FixedDecision("llm", 0.9, true), clean, fallbackScorer = llm, thresholds = thresholds).score(req, CallBudget(10))
        assertEquals("no minor issue, no extra llm call", 1, llm.calls)
    }
}
