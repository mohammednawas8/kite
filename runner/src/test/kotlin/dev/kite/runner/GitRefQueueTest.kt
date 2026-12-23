package dev.kite.runner

import com.sun.net.httpserver.HttpServer
import dev.kite.spec.SpecLoader
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.net.InetSocketAddress
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.concurrent.thread

class GitRefQueueTest {
    /** A stand-in for GitHub's git refs API: creating a ref that exists answers 422, as GitHub does. */
    private val refs: MutableSet<String> = ConcurrentHashMap.newKeySet()
    private val tokens = CopyOnWriteArrayList<String>()
    private val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0).apply {
        createContext("/") { ex ->
            tokens += ex.requestHeaders.getFirst("Authorization").orEmpty()
            val path = ex.requestURI.path
            val body = ex.requestBody.readBytes().decodeToString()
            val (status, reply) = when {
                ex.requestMethod == "POST" && path == "/repos/o/r/git/refs" -> {
                    val ref = Regex("\"ref\"\\s*:\\s*\"([^\"]+)\"").find(body)!!.groupValues[1]
                    if (refs.add(ref)) 201 to "{}" else 422 to """{"message":"Reference already exists"}"""
                }
                ex.requestMethod == "GET" && path.startsWith("/repos/o/r/git/matching-refs/") -> {
                    val prefix = "refs/" + path.substringAfter("matching-refs/")
                    val page = Regex("[?&]page=(\\d+)").find(ex.requestURI.query.orEmpty())?.groupValues?.get(1)?.toInt() ?: 1
                    200 to refs.filter { it.startsWith(prefix) }.sorted().drop((page - 1) * 100).take(100).joinToString(",", "[", "]") { """{"ref":"$it"}""" }
                }
                ex.requestMethod == "DELETE" && path.startsWith("/repos/o/r/git/refs/") ->
                    (if (refs.remove("refs/" + path.substringAfter("git/refs/"))) 204 else 422) to ""
                else -> 404 to "{}"
            }
            val bytes = reply.toByteArray()
            ex.sendResponseHeaders(status, if (bytes.isEmpty()) -1 else bytes.size.toLong()); if (bytes.isNotEmpty()) ex.responseBody.use { it.write(bytes) } else ex.close()
        }
        start()
    }

    @After fun stop() = server.stop(0)

    private fun specs(n: Int) = (1..n).map { SpecLoader.parse("key: t$it\nname: T$it\nlabels: [android]\ninstructions: |-\n  Tap Continue.\n") }
    private fun queue(n: Int, run: String = "77-1") =
        GitRefQueue(specs(n), "http://127.0.0.1:${server.address.port}", "o/r", "abc123", run, "secret-token")

    @Test
    fun `runners sharing a queue each get different tests and together get them all`() {
        val taken = CopyOnWriteArrayList<String>()
        (1..3).map { thread { val q = queue(120); while (true) taken += (q.next() ?: break).key } }.forEach { it.join() }
        assertEquals("no test handed out twice", taken.size, taken.toSet().size)
        assertEquals("every test handed out, past the first page of 100 claims", 120, taken.size)
    }

    @Test
    fun `a test that was given back goes to another runner, not back to the one that failed it`() {
        val first = queue(1)
        val spec = first.next()!!
        first.giveBack(spec)
        assertNull("the runner whose device failed does not take it again", first.next())
        assertEquals("t1", queue(1).next()?.key)
    }

    @Test
    fun `claims of another workflow run are ignored`() {
        queue(1, run = "76-1").next()
        assertEquals("t1", queue(1, run = "77-1").next()?.key)
    }

    @Test
    fun `every request carries the token`() {
        queue(1).next()
        assertEquals(setOf("Bearer secret-token"), tokens.toSet())
    }
}
