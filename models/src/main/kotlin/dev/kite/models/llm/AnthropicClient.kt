package dev.kite.models.llm

import com.fasterxml.jackson.databind.JsonNode
import com.fasterxml.jackson.databind.ObjectMapper
import com.fasterxml.jackson.databind.node.ObjectNode
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.time.Duration
import java.util.Base64

/** A text-in, text-out LLM call, optionally with one screenshot. */
interface LlmClient {
    val model: String
    fun complete(system: String, prompt: String, image: ByteArray? = null, maxTokens: Int = 1024): String
}

class LlmException(message: String, cause: Throwable? = null) : Exception(message, cause)

/** Sends the request and returns the JSON body of a 200 reply. Retries rate limits, server errors and network failures with backoff. */
internal fun postWithRetry(http: HttpClient, request: HttpRequest, maxRetries: Int, sleep: (Long) -> Unit = Thread::sleep): JsonNode {
    val mapper = ObjectMapper()
    fun backoff(attempt: Int) = sleep(1_000L * (1 shl (attempt - 1)))
    // Rate limits are per minute, and parallel devices share one key: 5 s, 20 s, 45 s outlasts the window.
    fun rateLimitBackoff(attempt: Int) = sleep(listOf(5_000L, 20_000L, 45_000L).getOrElse(attempt - 1) { 45_000L })
    var attempt = 0
    while (true) {
        val response = try {
            http.send(request, HttpResponse.BodyHandlers.ofString())
        } catch (e: Exception) {
            if (++attempt > maxRetries) throw LlmException("LLM request failed: ${e.message}", e)
            backoff(attempt); continue
        }
        when {
            response.statusCode() == 200 -> return mapper.readTree(response.body())
            response.statusCode() == 429 || response.statusCode() >= 500 -> {
                if (++attempt > maxRetries) throw LlmException("LLM API returned ${response.statusCode()} after $maxRetries retries")
                if (response.statusCode() == 429) rateLimitBackoff(attempt) else backoff(attempt)
            }
            else -> throw LlmException("LLM API returned ${response.statusCode()}: ${response.body().take(300)}")
        }
    }
}

/** The client for a model name: `gemini-*` goes to Google, anything else to Anthropic. Key env and base URL default per provider. */
fun llmClientFromEnv(model: String, apiKeyEnv: String?, baseUrl: String?): LlmClient {
    val gemini = model.startsWith("gemini")
    val env = apiKeyEnv ?: if (gemini) "GEMINI_API_KEY" else "ANTHROPIC_API_KEY"
    val key = System.getenv(env)?.takeIf { it.isNotBlank() }
        ?: throw LlmException("Set $env to use the LLM, or use models.decision: heuristic for an offline dry run")
    return if (gemini) GeminiClient(key, model, baseUrl ?: GeminiClient.DEFAULT_BASE_URL)
    else AnthropicClient(key, model, baseUrl ?: "https://api.anthropic.com")
}

/** Calls Anthropic's Messages API (https://docs.claude.com). Retries rate limits and server errors with backoff. */
class AnthropicClient(
    private val apiKey: String,
    override val model: String,
    private val baseUrl: String = "https://api.anthropic.com",
    private val http: HttpClient = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(20)).build(),
    private val maxRetries: Int = 3,
) : LlmClient {

    private val mapper = ObjectMapper()

    override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int): String {
        val body = mapper.createObjectNode().apply {
            put("model", model)
            put("max_tokens", maxTokens + REPLY_HEADROOM)
            put("system", system)
            putArray("messages").addObject().apply {
                put("role", "user")
                val content = putArray("content")
                if (image != null) {
                    content.addObject().apply {
                        put("type", "image")
                        set<ObjectNode>("source", mapper.createObjectNode().apply {
                            put("type", "base64")
                            put("media_type", "image/png")
                            put("data", Base64.getEncoder().encodeToString(image))
                        })
                    }
                }
                content.addObject().put("type", "text").put("text", prompt)
            }
        }
        val request = HttpRequest.newBuilder(URI.create("$baseUrl/v1/messages"))
            .timeout(Duration.ofSeconds(90))
            .header("x-api-key", apiKey)
            .header("anthropic-version", "2023-06-01")
            .header("content-type", "application/json")
            .POST(HttpRequest.BodyPublishers.ofString(mapper.writeValueAsString(body)))
            .build()

        val json = postWithRetry(http, request, maxRetries)
        return json.path("content").filter { it.path("type").asText() == "text" }
            .joinToString("") { it.path("text").asText() }
    }

    companion object {
        /** Claude writes longer reasons than the callers' budgets assume; a reply cut short loses its closing brace. */
        const val REPLY_HEADROOM = 1024
    }

}
