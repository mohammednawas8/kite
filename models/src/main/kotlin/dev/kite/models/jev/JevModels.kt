package dev.kite.models.jev

import com.fasterxml.jackson.databind.ObjectMapper
import dev.kite.models.ScoreRequest
import dev.kite.models.StepScore
import dev.kite.models.StepScorer
import dev.kite.models.llm.LlmException
import dev.kite.models.llm.postWithRetry
import java.awt.RenderingHints
import java.awt.image.BufferedImage
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.time.Duration
import java.util.Base64
import javax.imageio.ImageIO

/**
 * A typed-decision model: given some state and a fixed list of options, it returns which option it picks
 * and a probability for each. This is the shape TypeSafe AI describes for Jev
 * ("unstructured state in, typed probabilistic decisions out").
 */
interface TypedDecisionClient {
    /** [image] is an optional PNG screenshot; mark where it belongs in [context] with [IMAGE_PLACEHOLDER]. */
    fun choose(context: String, question: String, options: List<String>, image: ByteArray? = null): Choice

    /** The probability of "yes" for each question, asked over the same [context]. */
    fun yesNo(context: String, questions: List<String>, image: ByteArray? = null): List<Double> =
        questions.map { choose(context, it, listOf("yes", "no"), image).probabilities.getOrElse(0) { 0.0 } }

    companion object {
        const val IMAGE_PLACEHOLDER = "[[SCREENSHOT]]"
    }
}

data class Choice(val index: Int, val probabilities: List<Double>) {
    val probability: Double get() = probabilities.getOrElse(index) { 0.0 }
}

/**
 * Step scores through a [TypedDecisionClient]: a yes/no question, so the answer is a calibrated
 * probability and never free text. Jev only judges; the LLM picks the actions.
 */
class JevModels(private val client: TypedDecisionClient) : StepScorer {
    override val id = "jev"
    override val costly = false // Fractions of a cent per call; not counted against the LLM budget.

    override fun score(request: ScoreRequest): StepScore {
        val context = buildString {
            request.testName?.let { appendLine("Test: $it") }
            appendLine("Step goal: ${request.step.goal}")
            appendLine("Expected outcome: ${request.step.expectedOutcome}")
            appendLine("Actions taken: ${request.actionsTaken.joinToString("; ")}")
            request.before?.let { appendLine("Screen before:"); appendLine(it.render()) }
            // An outcome spread over several screens (a scrolled list) is only fully visible across all of them.
            request.renderSeenDuringStep()?.let {
                appendLine("Screens seen during this step, oldest first; what they showed counts as seen in this step:"); appendLine(it)
            }
            appendLine("Screen after:"); appendLine(request.after.render())
            // The picture carries what the element list can't: ticks, colours, greyed-out buttons.
            if (request.after.screenshot != null) append("Screenshot after: ${TypedDecisionClient.IMAGE_PLACEHOLDER}")
        }
        val (purpose, exact) = client.yesNo(context, listOf(PURPOSE, EXACT), request.after.screenshot)
        // Purpose reached but not an exact match is a minor issue. Jev can't say what differs; the router asks the LLM for that.
        val minor = if (purpose >= 0.5 && exact < 0.5) listOf(UNDESCRIBED_MINOR) else emptyList()
        return StepScore(probability = purpose, reasoning = null, model = id, minorIssues = minor)
    }

    companion object {
        const val PURPOSE = "Did this test step achieve its goal: did the action work, and is the app on the screen or in the state the goal leads to? " +
            "Judge from the screen after the actions; when the goal is a change, compare it with the screen before. " +
            "When the outcome is about content such as items in a list, it is reached if every part appeared on the screen before, a screen seen during this step or the screen after, even if never all at once: a scrolled list never shows everything together. " +
            "A section title, heading or label that the expected outcome names but that is missing or worded differently does not count against it, as long as this is the right screen. " +
            "Be strict about amounts, limits, error messages, money movement and security: if the expected outcome names one of those and it is absent or different, answer no."
        const val EXACT = "Does the screen after the actions match the expected outcome exactly, including every label, text and detail it names?"
        const val UNDESCRIBED_MINOR = "The step achieved its purpose, but the screen does not match the expected outcome exactly."
    }
}

/**
 * Calls TypeSafe's System One API (POST /v1/systemone, https://docs.typesafe.ai/api).
 * A yes/no question goes out as a "noul" question, whose answer is the calibrated probability of yes;
 * anything else goes out as a "choice" question with one probability per option.
 */
class JevHttpClient(
    private val endpoint: String?,
    private val apiKey: String?,
    private val model: String = "jev-latest",
    private val http: HttpClient = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(20)).build(),
    private val maxRetries: Int = 3,
) : TypedDecisionClient {
    private val mapper = ObjectMapper()

    override fun yesNo(context: String, questions: List<String>, image: ByteArray?): List<Double> {
        val answers = ask(context, image) { all -> questions.forEachIndexed { i, q -> all.putObject("q$i").put("type", "noul").put("instructions", q) } }
        return questions.indices.map { i ->
            answers.path("q$i").path("noul").takeIf { it.isNumber }?.asDouble()
                ?: throw LlmException("Jev reply had no 'noul' probability for question ${i + 1}: ${answers.toString().take(200)}")
        }
    }

    override fun choose(context: String, question: String, options: List<String>, image: ByteArray?): Choice {
        if (options == listOf("yes", "no")) return yesNo(context, listOf(question), image).single().let { Choice(if (it >= 0.5) 0 else 1, listOf(it, 1 - it)) }
        val answer = ask(context, image) { all ->
            all.putObject("q").put("type", "choice").put("instructions", question)
                .putObject("criteria").also { c -> options.forEachIndexed { i, o -> c.put("o$i", o) } }
        }.path("q")
        val probabilities = options.indices.map { answer.path("probabilities").path("o$it").asDouble(0.0) }
        return Choice(probabilities.indices.maxBy { probabilities[it] }, probabilities)
    }

    /** One request with every question [addQuestions] adds; returns the "answers" object. */
    private fun ask(context: String, image: ByteArray?, addQuestions: (com.fasterxml.jackson.databind.node.ObjectNode) -> Unit): com.fasterxml.jackson.databind.JsonNode {
        if (apiKey.isNullOrBlank()) throw LlmException("Jev API key is not set (models.jev.api_key_env, default JEV_API_KEY)")
        val body = mapper.createObjectNode().apply {
            put("model", model)
            put("state", context)
            if (image != null) {
                putObject("assets").putObject(TypedDecisionClient.IMAGE_PLACEHOLDER)
                    .put("type", "image").put("format", "png")
                    .put("data_base64", Base64.getEncoder().encodeToString(fitForJev(image)))
            }
            addQuestions(putObject("questions"))
        }
        val request = HttpRequest.newBuilder(URI.create(endpoint ?: DEFAULT_ENDPOINT))
            .timeout(Duration.ofSeconds(30))
            .header("Authorization", "Bearer $apiKey")
            .header("content-type", "application/json")
            .apply { if (image != null) header("TypeSafe-Danger-Zone-Images", "true") }
            .POST(HttpRequest.BodyPublishers.ofString(mapper.writeValueAsString(body)))
            .build()
        return postWithRetry(http, request, maxRetries).path("answers")
    }

    companion object {
        const val DEFAULT_ENDPOINT = "https://api.typesafe.ai/v1/systemone"

        /** Jev refused a 1344x2992 and an 896-wide phone screenshot ("Invalid image dimensions") and took 672 wide. */
        const val MAX_IMAGE_WIDTH = 672

        /** Scales a PNG down to [MAX_IMAGE_WIDTH] wide; a smaller one, or bytes that aren't an image, pass through. */
        fun fitForJev(png: ByteArray): ByteArray {
            val source = runCatching { ImageIO.read(ByteArrayInputStream(png)) }.getOrNull() ?: return png
            if (source.width <= MAX_IMAGE_WIDTH) return png
            val height = source.height * MAX_IMAGE_WIDTH / source.width
            val scaled = BufferedImage(MAX_IMAGE_WIDTH, height, BufferedImage.TYPE_INT_RGB)
            scaled.createGraphics().apply {
                setRenderingHint(RenderingHints.KEY_INTERPOLATION, RenderingHints.VALUE_INTERPOLATION_BILINEAR)
                drawImage(source, 0, 0, MAX_IMAGE_WIDTH, height, null); dispose()
            }
            return ByteArrayOutputStream().also { ImageIO.write(scaled, "png", it) }.toByteArray()
        }
    }
}
