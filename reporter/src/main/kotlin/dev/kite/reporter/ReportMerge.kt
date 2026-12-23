package dev.kite.reporter

import com.fasterxml.jackson.databind.JsonNode
import com.fasterxml.jackson.databind.ObjectMapper
import dev.kite.verdict.TestVerdict
import java.nio.file.Files
import java.nio.file.Path
import kotlin.io.path.name

/**
 * Turns the result folders of several machines into one: every test folder is copied into [out] and one summary is
 * written over all of them. Used by the last job of a CI run, where each runner uploaded its own results.
 */
object ReportMerge {
    private val mapper = ObjectMapper()

    /**
     * [expected] maps the key of every test that should have run to its name. One that no input holds comes back as an
     * infra error, so a runner that died cannot make its tests disappear. Returns each test's result.
     */
    fun merge(inputs: List<Path>, out: Path, expected: Map<String, String>, platform: String): List<TestRun> {
        Files.createDirectories(out)
        val found = inputs.flatMap { root ->
            Files.walk(root, 4).use { paths -> paths.filter { it.name == "report.json" }.toList() }
        }.map { it.parent to read(it) }
            // A test's result is its latest run, so order by start time, not by which runner's folder came first.
            .sortedWith(compareBy({ it.second.key }, { it.second.startedAt }))

        val runs = found.map { (dir, run) ->
            var target = out.resolve(dir.name)
            var n = 2
            while (Files.exists(target)) target = out.resolve("${dir.name}-run${n++}") // The same test ran on two runners.
            copy(dir, target)
            run.copy(dir = target.toString())
        }
        val missing = (expected.keys - runs.map { it.key }.toSet()).sorted().map { key ->
            val dir = out.resolve("$key-$platform-not-run")
            TestRun(
                key = key, name = expected.getValue(key), instructions = "", platform = platform, appVersion = null,
                verdict = TestVerdict.INFRA_ERROR, reasons = listOf("No runner finished this test: a runner took it and stopped, or none was left to take it"),
                steps = emptyList(), checks = emptyList(), hooks = emptyList(), plan = "not run", startedAt = "", durationMillis = 0,
                modelCalls = 0, videoFiles = emptyList(), explanation = null, dir = dir.toString(),
            ).also { Reporter(null).write(it) }
        }
        val all = runs + missing
        Reporter(null).writeSummary(out, all)
        return finalAttempts(all)
    }

    /**
     * shortcut: reads only what the summary shows (steps, checks and hooks stay in the copied report.html), so the
     * merged summary has no minor-issue badge; read the full report when the summary needs more.
     */
    private fun read(file: Path): TestRun {
        val json: JsonNode = mapper.readTree(file.toFile())
        return TestRun(
            key = json.path("key").asText(), name = json.path("name").asText(), instructions = "",
            platform = json.path("platform").asText(), appVersion = json.path("appVersion").textValue(),
            verdict = TestVerdict.valueOf(json.path("verdict").asText()), reasons = json.path("reasons").map { it.asText() },
            steps = emptyList(), checks = emptyList(), hooks = emptyList(), plan = json.path("plan").asText(),
            startedAt = json.path("startedAt").asText(), durationMillis = json.path("durationMillis").asLong(),
            modelCalls = json.path("modelCalls").asInt(), videoFiles = emptyList(), explanation = json.path("explanation").textValue(),
            dir = file.parent.toString(), attempt = json.path("attempt").asInt(1), device = json.path("device").textValue(),
        )
    }

    private fun copy(from: Path, to: Path) {
        Files.walk(from).use { paths ->
            paths.forEach { source ->
                val target = to.resolve(from.relativize(source).toString())
                if (Files.isDirectory(source)) Files.createDirectories(target) else Files.copy(source, target)
            }
        }
    }
}
