package dev.kite.models

import com.fasterxml.jackson.databind.ObjectMapper
import com.sun.net.httpserver.HttpServer
import dev.kite.models.llm.GeminiClient
import dev.kite.models.llm.LlmException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.InetSocketAddress

class GeminiClientTest {
    /** Runs [block] against a local server that answers every request with [reply] and records what it got. */
    private fun withServer(reply: String, block: (GeminiClient, () -> Triple<String, String?, String>) -> Unit) {
        var seen = Triple("", null as String?, "")
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/") { ex ->
            seen = Triple(ex.requestURI.path, ex.requestHeaders.getFirst("x-goog-api-key"), ex.requestBody.readBytes().decodeToString())
            val bytes = reply.toByteArray()
            ex.sendResponseHeaders(200, bytes.size.toLong()); ex.responseBody.use { it.write(bytes) }
        }
        server.start()
        try { block(GeminiClient("k", "gemini-test", "http://127.0.0.1:${server.address.port}")) { seen } } finally { server.stop(0) }
    }

    @Test
    fun `sends system, image and prompt and returns the text without thoughts`() {
        val reply = """{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true},{"text":"{\"a\":"},{"text":"1}"}]},"finishReason":"STOP"}]}"""
        withServer(reply) { client, seen ->
            assertEquals("""{"a":1}""", client.complete("be brief", "what now?", byteArrayOf(1, 2, 3), maxTokens = 100))
            val (path, key, body) = seen()
            assertEquals("/v1beta/models/gemini-test:generateContent", path)
            assertEquals("k", key)
            val json = ObjectMapper().readTree(body)
            assertEquals("be brief", json.at("/systemInstruction/parts/0/text").asText())
            assertEquals("AQID", json.at("/contents/0/parts/0/inlineData/data").asText())
            assertEquals("what now?", json.at("/contents/0/parts/1/text").asText())
            assertTrue(json.at("/generationConfig/maxOutputTokens").asInt() > 100)
        }
    }

    @Test
    fun `an empty reply is an error that names the finish reason`() {
        withServer("""{"candidates":[{"finishReason":"MAX_TOKENS"}]}""") { client, _ ->
            val e = assertThrows(LlmException::class.java) { client.complete("s", "p") }
            assertTrue(e.message!!.contains("MAX_TOKENS"))
        }
    }
}
