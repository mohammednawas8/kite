package dev.kite.models

import com.fasterxml.jackson.databind.ObjectMapper
import com.sun.net.httpserver.HttpServer
import dev.kite.models.jev.JevHttpClient
import org.junit.Assert.assertEquals
import org.junit.Test
import java.net.InetSocketAddress

class JevHttpClientTest {
    private var imagesHeader: String? = null

    private fun withServer(reply: String, block: (JevHttpClient, () -> Pair<String?, String>) -> Unit) {
        var seen: Pair<String?, String> = null to ""
        imagesHeader = null
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/") { ex ->
            seen = ex.requestHeaders.getFirst("Authorization") to ex.requestBody.readBytes().decodeToString()
            imagesHeader = ex.requestHeaders.getFirst("TypeSafe-Danger-Zone-Images")
            val bytes = reply.toByteArray()
            ex.sendResponseHeaders(200, bytes.size.toLong()); ex.responseBody.use { it.write(bytes) }
        }
        server.start()
        try { block(JevHttpClient("http://127.0.0.1:${server.address.port}/v1/systemone", "k", "jev-test")) { seen } } finally { server.stop(0) }
    }

    @Test
    fun `yes-no goes out as a noul question and its probability comes back as yes`() {
        withServer("""{"model":"jev-1","answers":{"q0":{"type":"noul","noul":0.9}},"usage":{}}""") { client, seen ->
            val choice = client.choose("the screen", "did it work?", listOf("yes", "no"))
            assertEquals(0, choice.index); assertEquals(0.9, choice.probabilities[0], 1e-9); assertEquals(0.1, choice.probabilities[1], 1e-9)
            val (auth, body) = seen()
            assertEquals("Bearer k", auth)
            val json = ObjectMapper().readTree(body)
            assertEquals("jev-test", json.path("model").asText())
            assertEquals("the screen", json.path("state").asText())
            assertEquals("noul", json.at("/questions/q0/type").asText())
            assertEquals("did it work?", json.at("/questions/q0/instructions").asText())
        }
    }

    @Test
    fun `other options go out as a choice question with one probability per option`() {
        withServer("""{"answers":{"q":{"type":"choice","choice":"o1","probabilities":{"o0":0.2,"o1":0.7,"o2":0.1}}}}""") { client, seen ->
            val choice = client.choose("s", "which?", listOf("a", "b", "c"))
            assertEquals(1, choice.index); assertEquals(listOf(0.2, 0.7, 0.1), choice.probabilities)
            assertEquals("b", ObjectMapper().readTree(seen().second).at("/questions/q/criteria/o1").asText())
        }
    }

    @Test
    fun `a screenshot goes out scaled down as an image asset with the images header`() {
        val big = java.io.ByteArrayOutputStream().also {
            javax.imageio.ImageIO.write(java.awt.image.BufferedImage(1344, 2992, java.awt.image.BufferedImage.TYPE_INT_RGB), "png", it)
        }.toByteArray()
        withServer("""{"answers":{"q0":{"type":"noul","noul":0.99}}}""") { client, seen ->
            client.choose("Screenshot after: [[SCREENSHOT]]", "ticked?", listOf("yes", "no"), big)
            assertEquals("true", imagesHeader)
            val asset = ObjectMapper().readTree(seen().second).path("assets").path("[[SCREENSHOT]]")
            assertEquals("image", asset.path("type").asText()); assertEquals("png", asset.path("format").asText())
            val sent = javax.imageio.ImageIO.read(java.io.ByteArrayInputStream(java.util.Base64.getDecoder().decode(asset.path("data_base64").asText())))
            assertEquals(672, sent.width); assertEquals(1496, sent.height)
        }
        withServer("""{"answers":{"q0":{"type":"noul","noul":0.5}}}""") { client, seen ->
            client.choose("text only", "q?", listOf("yes", "no"))
            assertEquals("no image, no header", null, imagesHeader)
            assertEquals(true, ObjectMapper().readTree(seen().second).path("assets").isMissingNode)
        }
    }

    @Test
    fun `several yes-no questions go out in one request and come back in order`() {
        withServer("""{"answers":{"q0":{"type":"noul","noul":0.97},"q1":{"type":"noul","noul":0.2}}}""") { client, seen ->
            assertEquals(listOf(0.97, 0.2), client.yesNo("s", listOf("purpose?", "exact?")))
            val questions = ObjectMapper().readTree(seen().second).path("questions")
            assertEquals(2, questions.size())
            assertEquals("exact?", questions.at("/q1/instructions").asText())
        }
    }
}
