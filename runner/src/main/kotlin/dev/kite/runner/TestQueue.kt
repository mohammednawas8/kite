package dev.kite.runner

import dev.kite.spec.TestSpec
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.time.Duration
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedDeque

/** Where workers get their next test. A local run keeps the tests in memory; CI runners share one queue across machines. */
interface TestQueue {
    /** True when other machines take tests from the same queue. */
    val shared: Boolean get() = false

    /** The next test nobody has taken, or null when none are left. */
    fun next(): TestSpec?

    /** Returns a test whose device failed, so another worker can run it. */
    fun giveBack(spec: TestSpec)
}

class LocalQueue(specs: List<TestSpec>) : TestQueue {
    private val waiting = ConcurrentLinkedDeque(specs)
    override fun next(): TestSpec? = waiting.poll()
    override fun giveBack(spec: TestSpec) { waiting.add(spec) }
}

/**
 * A queue shared by the runners of one GitHub Actions run, with no service of its own. Every runner has the same
 * test list (same commit); a runner takes a test by creating the git ref `refs/kite/<run>/<test key>`. GitHub creates
 * a ref atomically and refuses a second one with the same name, so exactly one runner gets each test.
 * The refs are not branches or tags and do not show in the GitHub UI; the workflow's last job deletes them.
 *
 * shortcut: a runner that dies keeps its claim, so its test is reported as never finished; move to a queue with
 * claim timeouts (e.g. SQS) when runners die often enough to matter.
 */
class GitRefQueue(
    private val specs: List<TestSpec>,
    private val apiUrl: String,
    private val repository: String,
    private val sha: String,
    private val runId: String,
    private val token: String,
    private val http: HttpClient = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(15)).build(),
) : TestQueue {
    override val shared = true
    private val givenBack: MutableSet<String> = ConcurrentHashMap.newKeySet()

    @Synchronized
    override fun next(): TestSpec? {
        val taken = claimed()
        // A test this runner gave back failed on its device; leave it for the other runners.
        return specs.firstOrNull { it.key !in taken && it.key !in givenBack && claim(it.key) }
    }

    override fun giveBack(spec: TestSpec) {
        givenBack += spec.key
        send("DELETE", "/repos/$repository/git/refs/kite/$runId/${spec.key}")
    }

    private fun claim(key: String): Boolean {
        val response = send("POST", "/repos/$repository/git/refs", """{"ref":"refs/kite/$runId/$key","sha":"$sha"}""")
        return when (response.statusCode()) {
            201 -> true
            422 -> false // "Reference already exists": another runner was first.
            else -> throw IllegalStateException("Test queue: GitHub answered ${response.statusCode()} to a claim: ${response.body().take(300)}")
        }
    }

    private fun claimed(): Set<String> {
        val keys = mutableSetOf<String>()
        var page = 1
        while (true) {
            val response = send("GET", "/repos/$repository/git/matching-refs/kite/$runId/?per_page=$PAGE&page=$page")
            if (response.statusCode() != 200) throw IllegalStateException("Test queue: GitHub answered ${response.statusCode()} to the list of claims: ${response.body().take(300)}")
            val found = REF.findAll(response.body()).map { it.groupValues[1] }.filter { it.startsWith("$runId/") }.map { it.removePrefix("$runId/") }.toList()
            keys += found
            if (found.size < PAGE) return keys
            page++
        }
    }

    private fun send(method: String, path: String, body: String? = null): HttpResponse<String> {
        val request = HttpRequest.newBuilder(URI.create(apiUrl.trimEnd('/') + path))
            .timeout(Duration.ofSeconds(30))
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/vnd.github+json")
            .method(method, body?.let { HttpRequest.BodyPublishers.ofString(it) } ?: HttpRequest.BodyPublishers.noBody())
            .build()
        var last: Exception? = null
        repeat(3) { attempt ->
            try {
                val response = http.send(request, HttpResponse.BodyHandlers.ofString())
                if (response.statusCode() < 500) return response
                last = IllegalStateException("GitHub answered ${response.statusCode()}")
            } catch (e: java.io.IOException) {
                last = e
            }
            Thread.sleep(1000L * (attempt + 1))
        }
        throw IllegalStateException("Test queue: could not reach GitHub: ${last?.message}", last)
    }

    companion object {
        private const val PAGE = 100
        private val REF = Regex("\"ref\"\\s*:\\s*\"refs/kite/([^\"]+)\"")

        /** Built from the variables GitHub Actions sets on every runner. The token needs `contents: write`. */
        fun fromEnv(specs: List<TestSpec>, env: (String) -> String? = System::getenv): GitRefQueue {
            fun need(name: String) = env(name)?.takeIf { it.isNotBlank() }
                ?: throw IllegalStateException("--queue github needs $name; it is set inside GitHub Actions (pass GITHUB_TOKEN to the step)")
            return GitRefQueue(
                specs = specs,
                apiUrl = env("GITHUB_API_URL")?.takeIf { it.isNotBlank() } ?: "https://api.github.com",
                repository = need("GITHUB_REPOSITORY"),
                sha = need("GITHUB_SHA"),
                // A re-run of failed jobs is a new attempt with a clean queue.
                runId = need("GITHUB_RUN_ID") + "-" + (env("GITHUB_RUN_ATTEMPT") ?: "1"),
                token = need("GITHUB_TOKEN"),
            )
        }
    }
}
