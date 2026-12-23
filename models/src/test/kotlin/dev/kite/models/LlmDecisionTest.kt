package dev.kite.models

import dev.kite.driver.Action
import dev.kite.driver.Element
import dev.kite.driver.ElementRef
import dev.kite.driver.Role
import dev.kite.driver.Screen
import dev.kite.models.llm.LlmClient
import dev.kite.models.llm.LlmModels
import dev.kite.spec.PlanStep
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class LlmDecisionTest {
    private fun decide(reply: String): Decision {
        val client = object : LlmClient {
            override val model = "test"
            override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int) = reply
        }
        val screen = Screen(listOf(Element(ElementRef("@e1"), Role.TEXT, "0", "key0", null)), null)
        return LlmModels(client).decide(DecisionRequest("t", PlanStep(1, "Enter passcode 0000", "Home"), null, screen, emptyList()))
    }

    @Test
    fun `more_refs become extra keys of the same tap`() {
        val d = decide("""{"action":"tap","ref":"@e1","more_refs":["@e1","e1","@e1"],"confidence":0.9}""")
        assertEquals(Action.Tap(ElementRef("@e1"), List(3) { ElementRef("@e1") }), d.action)
    }

    @Test
    fun `extra keys stop at the first ref that is not on screen`() {
        val d = decide("""{"action":"tap","ref":"@e1","more_refs":["@e1","@e99","@e1"],"confidence":0.9}""")
        assertEquals(1, (d.action as Action.Tap).more.size)
    }

    @Test
    fun `the llm scorer returns minor issues without them lowering the score`() {
        fun score(reply: String) = LlmModels(object : LlmClient {
            override val model = "test"
            override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int) = reply
        }).score(ScoreRequest(PlanStep(1, "Tap Get Paid", "Get Paid screen with Request from section"), null, Screen(emptyList(), null), emptyList()))

        val minor = score("""{"goal_achieved":0.98,"critical_mismatch":false,"detail_mismatches":["No 'Request from' heading; a Search button is shown instead."," "],"reasoning":"Get paid screen is shown"}""")
        assertEquals(0.98, minor.probability, 1e-9)
        assertEquals(listOf("No 'Request from' heading; a Search button is shown instead."), minor.minorIssues)

        val major = score("""{"goal_achieved":0.9,"critical_mismatch":true,"detail_mismatches":[],"reasoning":"the maximum-amount error is missing"}""")
        assertEquals("a critical mismatch fails the step however sure the model is about the screen", true, major.probability <= 0.2)
    }

    /** Replies with each of [replies] in turn and records what it was asked. */
    private class ScriptedLlm(private vararg val replies: String) : LlmClient {
        override val model = "test"
        val systems = mutableListOf<String>()
        val prompts = mutableListOf<String>()
        override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int): String {
            systems += system; prompts += prompt
            return replies[prompts.size - 1]
        }
    }

    private val brokenReply = """{"goal_achieved":1.0,"critical_mismatch":false,"detail_mismatches":[],"reasoning":"shows the number "+971 55 376 2010" populated."}"""
    private val goodReply = """{"goal_achieved":1.0,"critical_mismatch":false,"detail_mismatches":[],"reasoning":"shows the number '+971 55 376 2010' populated."}"""
    private fun scoreWith(llm: LlmClient) =
        LlmModels(llm).score(ScoreRequest(PlanStep(1, "Enter the number", "OTP screen"), null, Screen(emptyList(), null), emptyList()))

    @Test
    fun `a reply that is not valid JSON is asked for once more, with the broken reply quoted back`() {
        val llm = ScriptedLlm(brokenReply, goodReply)
        assertEquals(1.0, scoreWith(llm).probability, 0.0)
        assertEquals(2, llm.prompts.size)
        assertTrue(llm.prompts[1].contains("not valid JSON") && llm.prompts[1].contains(brokenReply))
    }

    @Test
    fun `two invalid replies in a row are a model error`() {
        org.junit.Assert.assertThrows(dev.kite.models.llm.LlmException::class.java) { scoreWith(ScriptedLlm(brokenReply, brokenReply)) }
    }

    @Test
    fun `every JSON prompt carries the strict output rules`() {
        val llm = ScriptedLlm(goodReply)
        scoreWith(llm)
        assertTrue(llm.systems.single().contains("never put a raw double quote inside a string"))
    }
}

class SeenDuringStepTest {
    private fun screen(vararg texts: String) = Screen(texts.mapIndexed { i, t -> Element(ElementRef("@e$i"), Role.TEXT, t, null, null) }, null)

    @Test
    fun `the llm scorer sees the screens passed through during the step`() {
        val prompts = mutableListOf<String>()
        val llm = object : LlmClient {
            override val model = "test"
            override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int): String {
                prompts += prompt
                return """{"goal_achieved":1.0,"critical_mismatch":false,"detail_mismatches":[],"reasoning":"ok"}"""
            }
        }
        val step = PlanStep(1, "Scroll and verify all six sorts", "Insertion, Selection, Bubble, Quick, Merge and Heap Sort are listed")
        LlmModels(llm).score(ScoreRequest(step, screen("Insertion Sort", "Selection Sort"), screen("Heap Sort"), listOf("scroll down", "scroll down"),
            seenDuringStep = listOf(screen("Bubble Sort", "Quick Sort"), screen("Merge Sort"))))

        val prompt = prompts.single()
        assertTrue(prompt, prompt.contains("Screens seen during this step"))
        assertTrue(prompt, prompt.contains("Screen 1: Bubble Sort | Quick Sort"))
        assertTrue(prompt, prompt.contains("Screen 2: Merge Sort"))
        assertTrue("the earlier screens come before the current one", prompt.indexOf("Merge Sort") < prompt.lastIndexOf("Heap Sort"))
    }

    @Test
    fun `no seen screens adds nothing to the prompt`() {
        assertEquals(null, ScoreRequest(PlanStep(1, "g", "o"), null, screen("A"), emptyList()).renderSeenDuringStep())
    }
}

class PlannerIdTest {
    private fun named(name: String) = object : LlmClient {
        override val model = name
        override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int) = "{}"
    }

    @Test
    fun `a plan is credited to the planner model, not the decision model`() {
        val models = LlmModels(named("claude-haiku-5-5"), plannerClient = named("claude-opus-5-6"))
        assertEquals("llm:claude-opus-5-6", models.plannerId)
        assertEquals("llm:claude-haiku-5-5", models.id)
    }
}
