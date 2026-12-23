package dev.kite.models.llm

import com.fasterxml.jackson.databind.JsonNode
import com.fasterxml.jackson.databind.ObjectMapper
import dev.kite.driver.Action
import dev.kite.driver.Direction
import dev.kite.driver.ElementRef
import dev.kite.driver.Key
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

/** Planning, decisions, scoring and failure explanations backed by an LLM. Prompts ask for strict JSON. */
class LlmModels(
    private val client: LlmClient,
    private val plannerClient: LlmClient = client,
) : PlannerModel, DecisionModel, StepScorer, Explainer {

    override val id = "llm:${client.model}"
    override val plannerId = "llm:${plannerClient.model}"
    override val costly = true
    private val mapper = ObjectMapper()

    override fun plan(testName: String, instructions: String, knownVariables: Set<String>): List<PlanStep> {
        val system = """
            You are a senior QA engineer. Turn a mobile app test into small, ordered steps.
            Rules:
            - Each step is one user intention (e.g. "Enter the amount and tap Continue" is fine; a whole flow is not).
            - expected_outcome describes something visible on screen that proves the step worked.
            - If the step types text, put it in input_text. Keep {{variables}} exactly as written.
            - The last step must verify the end condition the instructions ask for.
            - Every step always runs. Never write a step for a screen marked optional or "if it appears": instead say in the
              goal of the step around it how to dismiss that screen should it show up.
            - A step that both acts and checks is one step: put the check in expected_outcome instead of adding a "verify" step.
            - Copy literal values the tester must see or type (amounts, names, exact labels) into the goal or expected_outcome.
            Reply with JSON only: {"steps":[{"goal":"...","expected_outcome":"...","input_text":"..."}]}
        """.trimIndent()
        val prompt = "Test: $testName\nAvailable variables: ${knownVariables.sorted().joinToString { "{{$it}}" }.ifEmpty { "none" }}\n\nInstructions:\n$instructions"
        val json = askJson(plannerClient, system, prompt, null, 8192) // long flows plan into 30+ steps
        val steps = json.path("steps")
        if (!steps.isArray || steps.isEmpty) throw LlmException("Planner returned no steps")
        return steps.mapIndexed { i, s ->
            PlanStep(
                index = i + 1,
                goal = s.path("goal").asText().ifBlank { throw LlmException("Planner step ${i + 1} has no goal") },
                expectedOutcome = s.path("expected_outcome").asText().ifBlank { throw LlmException("Planner step ${i + 1} has no expected_outcome") },
                inputText = s.path("input_text").textValue()?.takeIf { it.isNotBlank() },
            )
        }
    }

    override fun decide(request: DecisionRequest): Decision {
        val system = """
            You drive a mobile app to complete one test step. Choose exactly one next action.
            Use only refs from the element list. If the expected outcome is already on screen, answer "done".
            Do only what this step's goal says, completely: if it asks for two selections, make both before anything else.
            Never tap a button that moves the flow on (Continue, Next, Confirm, Submit, Pay, Send and the like) unless the goal names it;
            later steps do that. If the goal is fully done but the outcome is not confirmed, answer "wait", not another button.
            When the step needs several taps in a row on keys of the same screen (a passcode or PIN pad, digit keys),
            answer once: put the first key in ref and the remaining keys, in order, in more_refs. Repeat a ref to tap it again.
            Use more_refs only for keys that stay on screen between taps.
            If the element the goal needs is not in the list, it may be off screen: scroll to find it before anything else,
            toward the side the list's last line names ("More content below" or "above"), or down when it names none.
            Reply with JSON only:
            {"action":"tap|type|scroll|back|enter|hide_keyboard|wait|done","ref":"@e3","more_refs":["@e3"],"text":"...","direction":"up|down|left|right","confidence":0.0,"reasoning":"one sentence"}
        """.trimIndent()
        val prompt = buildString {
            appendLine("Step goal: ${request.step.goal}")
            appendLine("Expected outcome: ${request.step.expectedOutcome}")
            request.inputText?.let { appendLine("Text to enter in this step: $it") }
            if (request.history.isNotEmpty()) appendLine("Already done in this step: ${request.history.joinToString("; ")}")
            appendLine()
            appendLine("Screen elements:")
            append(request.screen.render())
        }
        val json = askJson(client, system, prompt, request.screen.screenshot, 400)
        return toDecision(json, request)
    }

    override fun score(request: ScoreRequest): StepScore {
        val system = """
            You judge one step of a mobile app test from the screen after the actions.
            When the goal is a change, compare the screen before with the screen after.
            The screen before, the screens seen during this step (when given) and the screen after are everything this
            step saw. When the outcome is about content, such as items in a list, it is reached if every part appeared
            on any of them. Do not lower goal_achieved because the parts were never on screen at the same time: a list
            that needs scrolling never shows everything at once.
            Answer three separate questions:
            1. goal_achieved (0.0 to 1.0): did the action work, and is the app now on the screen or in the state that the
               step's goal leads to? Judge this from the goal alone. Do not lower it because a detail of the expected
               outcome is absent. If the evidence is missing or ambiguous, give a low number. When the screen shows that
               state, answer 1.0: anything below 0.95 fails the step, so use it only for a specific doubt that your
               reasoning names, never because one screenshot cannot prove more.
            2. critical_mismatch (true or false): does the expected outcome name an amount, a limit, an error message,
               a money movement or a security check that is missing or wrong on screen?
            3. detail_mismatches (list): anything else the expected outcome names that is missing or different on screen,
               such as a section title, a heading, a label, copy or layout. One short sentence each. Only things the
               expected outcome names; an empty list when there are none.
            Reply with JSON only:
            {"goal_achieved":0.0,"critical_mismatch":false,"detail_mismatches":["..."],"reasoning":"one sentence naming the element that proves it"}
        """.trimIndent()
        val prompt = buildString {
            request.testName?.let { appendLine("Test: $it") }
            appendLine("Step goal: ${request.step.goal}")
            appendLine("Expected outcome: ${request.step.expectedOutcome}")
            appendLine("Actions taken: ${request.actionsTaken.joinToString("; ").ifEmpty { "none" }}")
            appendLine()
            // Outcomes like "the currencies are swapped" can only be judged against where the step started.
            request.before?.let { appendLine("Screen elements before the actions:"); appendLine(it.render()); appendLine() }
            request.renderSeenDuringStep()?.let { appendLine("Screens seen during this step, oldest first (text only):"); appendLine(it); appendLine() }
            appendLine("Screen elements after the actions (the screenshot shows this screen):")
            append(request.after.render())
        }
        val json = askJson(client, system, prompt, request.after.screenshot, 500)
        return StepScore(
            // Major: the goal was missed, or something critical (amount, limit, error, money, security) is wrong.
            probability = json.path("goal_achieved").asDouble(0.0).coerceIn(0.0, 1.0)
                .let { if (json.path("critical_mismatch").asBoolean(false)) minOf(it, CRITICAL_MISMATCH_SCORE) else it },
            reasoning = json.path("reasoning").textValue(),
            model = id,
            // Minor: the goal was reached but a named detail differs.
            minorIssues = json.path("detail_mismatches").mapNotNull { it.textValue()?.trim()?.takeIf(String::isNotEmpty) },
        )
    }

    override fun explain(context: FailureContext): String {
        val system = """
            You explain why a mobile E2E test failed, for the engineer reading the report.
            In 3-5 sentences: what went wrong, the evidence, and whether it looks like a UI change
            (the test or plan needs updating), a likely app bug, or an environment problem. Do not invent details.
        """.trimIndent()
        val prompt = buildString {
            appendLine("Test: ${context.testName}")
            appendLine("Instructions: ${context.instructions}")
            context.failedStepGoal?.let { appendLine("Failed step: $it (expected: ${context.failedStepExpected})") }
            if (context.checkFailures.isNotEmpty()) appendLine("Backend check failures: ${context.checkFailures.joinToString("; ")}")
            appendLine("Steps:"); context.stepSummaries.forEach { appendLine("- $it") }
            context.lastScreen?.let { appendLine("Last screen:\n$it") }
        }
        return client.complete(system, prompt, context.lastScreenshot, maxTokens = 500).trim()
    }

    /**
     * Asks for a JSON reply under strict output rules. A reply that still is not valid JSON (cheap models slip, most
     * often on a quote inside a string) is quoted back once with the parser's complaint; a second bad reply is an error.
     */
    private fun askJson(client: LlmClient, system: String, prompt: String, image: ByteArray?, maxTokens: Int): JsonNode {
        val strict = system.trimEnd() + "\n\n" + JSON_RULES
        val reply = client.complete(strict, prompt, image, maxTokens)
        return runCatching { Json.extract(mapper, reply) }.getOrElse { problem ->
            val detail = (problem.cause?.message ?: problem.message).orEmpty().lineSequence().first().take(200)
            val again = "$prompt\n\nYour previous reply was not valid JSON ($detail):\n$reply\n\nSend the same answer again as one valid JSON object, following the output rules exactly."
            Json.extract(mapper, client.complete(strict, again, image, maxTokens))
        }
    }

    private fun toDecision(json: JsonNode, request: DecisionRequest): Decision {
        val kind = json.path("action").asText("").lowercase()
        val ref = json.path("ref").textValue()?.let { ElementRef(if (it.startsWith("@")) it else "@$it") }
        val confidence = json.path("confidence").asDouble(0.5).coerceIn(0.0, 1.0)
        val reasoning = json.path("reasoning").textValue()
        val knownRef = ref != null && request.screen.find(ref) != null
        val action: Action? = when (kind) {
            "tap" -> ref?.takeIf { knownRef }?.let { first ->
                // A ref that isn't on screen ends the list there.
                val more = json.path("more_refs").mapNotNull { it.textValue() }
                    .map { ElementRef(if (it.startsWith("@")) it else "@$it") }
                    .takeWhile { request.screen.find(it) != null }.take(MAX_MORE_REFS)
                Action.Tap(first, more)
            }
            "type" -> ref?.takeIf { knownRef }?.let { Action.TypeText(it, json.path("text").textValue() ?: request.inputText.orEmpty()) }
            "scroll" -> Action.Scroll(runCatching { Direction.valueOf(json.path("direction").asText("down").uppercase()) }.getOrDefault(Direction.DOWN))
            "back" -> Action.PressKey(Key.BACK)
            "enter" -> Action.PressKey(Key.ENTER)
            "hide_keyboard" -> Action.HideKeyboard
            "wait" -> Action.Wait(1_000)
            else -> null
        }
        val done = kind == "done"
        // An action on a ref that isn't on screen is a hallucination: report zero confidence so the router escalates.
        return Decision(action, done, if (!done && action == null) 0.0 else confidence, reasoning, id)
    }

    companion object {
        val JSON_RULES = """
            Output rules. They are strict; a reply that breaks one is rejected:
            - Reply with exactly one JSON object and nothing else: no code fences, no text before or after it.
            - Use only the keys shown above, with double quotes around every key and every string.
            - never put a raw double quote inside a string. To quote on-screen text, use single quotes: 'Continue'.
            - No line breaks inside a string, no trailing commas, no comments.
        """.trimIndent()

        /** Low enough to fail a step under any sensible fail threshold. */
        const val CRITICAL_MISMATCH_SCORE = 0.05

        /** agent-device presses at most 16 keys in one command. */
        const val MAX_MORE_REFS = 15
    }
}

internal object Json {
    /** Pulls the first JSON object out of a model reply, tolerating code fences or stray text around it. */
    fun extract(mapper: ObjectMapper, reply: String): JsonNode {
        val start = reply.indexOf('{')
        val end = reply.lastIndexOf('}')
        if (start < 0 || end <= start) throw LlmException("Model reply had no JSON: ${reply.take(200)}")
        return runCatching { mapper.readTree(reply.substring(start, end + 1)) }
            .getOrElse { throw LlmException("Model reply had invalid JSON: ${reply.take(200)}", it) }
    }
}
