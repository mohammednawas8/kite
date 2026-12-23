package dev.kite.models

import com.sun.net.httpserver.HttpServer
import dev.kite.models.llm.postWithRetry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.net.InetSocketAddress
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.util.concurrent.atomic.AtomicInteger

class RateLimitRetryTest {
    /** Answers with each status in [statuses] in turn, then 200. Returns the waits postWithRetry asked for. */
    private fun waitsFor(vararg statuses: Int): List<Long> {
        val calls = AtomicInteger()
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/") { ex ->
            val status = statuses.getOrElse(calls.getAndIncrement()) { 200 }
            val bytes = "{}".toByteArray()
            ex.sendResponseHeaders(status, bytes.size.toLong()); ex.responseBody.use { it.write(bytes) }
        }
        server.start()
        val waits = mutableListOf<Long>()
        try {
            val request = HttpRequest.newBuilder(URI.create("http://127.0.0.1:${server.address.port}/")).POST(HttpRequest.BodyPublishers.ofString("{}")).build()
            postWithRetry(HttpClient.newHttpClient(), request, maxRetries = 3) { waits += it }
        } finally { server.stop(0) }
        return waits
    }

    @Test
    fun `a rate limit is waited out for longer than a per-minute window`() {
        val waits = waitsFor(429, 429, 429)
        assertTrue("three waits must outlast a one-minute limit, got $waits", waits.sum() > 60_000)
    }

    @Test
    fun `a server error keeps the short backoff`() = assertEquals(listOf(1000L, 2000L), waitsFor(500, 503))
}
