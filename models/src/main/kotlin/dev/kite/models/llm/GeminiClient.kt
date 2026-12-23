package dev.kite.models.llm

import com.fasterxml.jackson.databind.ObjectMapper
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.time.Duration
import java.util.Base64

/** Calls Google's Gemini API (generateContent, https://ai.google.dev/api/generate-content). */
class GeminiClient(
    private val apiKey: String,
    override val model: String,
    private val baseUrl: String = DEFAULT_BASE_URL,
    private val http: HttpClient = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(20)).build(),
    private val maxRetries: Int = 3,
) : LlmClient {

    private val mapper = ObjectMapper()

    override fun complete(system: String, prompt: String, image: ByteArray?, maxTokens: Int): String {
        val body = mapper.createObjectNode().apply {
            putObject("systemInstruction").putArray("parts").addObject().put("text", system)
            putArray("contents").addObject().apply {
                put("role", "user")
                val parts = putArray("parts")
                if (image != null) {
                    parts.addObject().putObject("inlineData")
                        .put("mimeType", "image/png")
                        .put("data", Base64.getEncoder().encodeToString(image))
                }
                parts.addObject().put("text", prompt)
            }
            // shortcut: thinking tokens count against maxOutputTokens, so add fixed headroom; set thinkingConfig per model if replies still come back cut off
            putObject("generationConfig").put("maxOutputTokens", maxTokens + THINKING_HEADROOM)
        }
        val request = HttpRequest.newBuilder(URI.create("$baseUrl/v1beta/models/$model:generateContent"))
            .timeout(Duration.ofSeconds(90))
            .header("x-goog-api-key", apiKey)
            .header("content-type", "application/json")
            .POST(HttpRequest.BodyPublishers.ofString(mapper.writeValueAsString(body)))
            .build()

        val candidate = postWithRetry(http, request, maxRetries).path("candidates").path(0)
        val text = candidate.path("content").path("parts")
            .filter { !it.path("thought").asBoolean() }
            .joinToString("") { it.path("text").asText() }
        // An empty reply would otherwise surface as a confusing "no JSON" error further up.
        if (text.isBlank()) throw LlmException("Gemini returned no text (finishReason=${candidate.path("finishReason").asText("none")})")
        return text
    }

    companion object {
        const val DEFAULT_BASE_URL = "https://generativelanguage.googleapis.com"
        const val THINKING_HEADROOM = 2048
    }
}
