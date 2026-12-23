package dev.kite.hooks

import com.fasterxml.jackson.databind.JsonNode
import com.fasterxml.jackson.databind.ObjectMapper
import dev.kite.spec.Check
import dev.kite.spec.CheckResult
import dev.kite.spec.HookCall
import dev.kite.spec.Variables
import java.io.File
import java.nio.file.Path
import java.util.concurrent.TimeUnit

class HookException(message: String) : Exception(message)

/**
 * Runs setup, check and teardown hooks. A hook is any executable registered in `kite.yaml`
 * (a shell script, a Kotlin script, a curl call...). Kite passes it:
 *  - KITE_HOOK: the hook name
 *  - KITE_PARAMS: the hook's parameters as JSON, plus one KITE_PARAM_<NAME> variable per parameter
 *  - KITE_VARS: all variables so far as JSON, plus one KITE_VAR_<NAME> per variable
 * The hook prints a JSON object on stdout. For setup hooks its top-level values become variables
 * (e.g. {"phone_number": "+971500000001"} makes {{phone_number}} available). For checks it is compared with `expect`.
 */
class HookRunner(
    private val hooks: Map<String, String>,
    private val workingDir: Path,
    private val timeoutMillis: Long = 60_000,
) {
    private val mapper = ObjectMapper()

    /** Runs setup hooks in order. Any failure stops the test as an infra error, since the test data isn't ready. */
    fun runSetup(calls: List<HookCall>, variables: Variables, outcomes: MutableList<HookOutcome> = mutableListOf()): List<HookOutcome> {
        calls.forEach { call ->
            val started = System.currentTimeMillis()
            val output = try {
                run(call.name, call.params, variables)
            } catch (e: HookException) {
                // Record the hook that broke before the test stops, so the report can show it.
                outcomes += HookOutcome(call.name, false, e.message ?: "failed", durationMillis = System.currentTimeMillis() - started)
                throw e
            }
            val newVars = values(output)
            variables.putAll(newVars)
            outcomes += HookOutcome(call.name, true, "set ${newVars.keys.sorted()}", newVars, System.currentTimeMillis() - started)
        }
        return outcomes
    }

    private fun values(output: JsonNode): Map<String, String> =
        output.fields().asSequence().filter { it.value.isValueNode }.associate { it.key to it.value.asText() }

    /** Runs backend checks. A check that can't run is reported as a failed check, never skipped silently. */
    fun runChecks(checks: List<Check>, variables: Variables): List<CheckResult> = checks.map { check ->
        try {
            val output = run(check.hook, check.params, variables)
            val mismatches = check.expect.mapNotNull { (path, expected) ->
                val actual = output.at("/" + path.replace('.', '/'))
                val wanted = (expected as? String)?.let(variables::interpolate) ?: expected
                if (matches(actual, wanted)) null else "$path: expected $wanted, got ${if (actual.isMissingNode) "nothing" else actual}"
            }
            CheckResult(check.hook, mismatches.isEmpty(), mismatches, mapper.convertValue(output, Map::class.java) as Map<String, Any?>)
        } catch (e: HookException) {
            CheckResult(check.hook, false, listOf(e.message ?: "hook failed"), emptyMap())
        }
    }

    /** Runs teardown hooks. Never throws: cleanup problems are reported but must not hide the test's own result. */
    fun runTeardown(calls: List<HookCall>, variables: Variables): List<HookOutcome> = calls.map { call ->
        val started = System.currentTimeMillis()
        val result = runCatching { run(call.name, call.params, variables) }
        val took = System.currentTimeMillis() - started
        result.fold({ HookOutcome(call.name, true, "ok", values(it), took) }, { HookOutcome(call.name, false, it.message ?: "failed", durationMillis = took) })
    }

    private fun run(name: String, params: Map<String, Any?>, variables: Variables): JsonNode {
        val command = hooks[name] ?: throw HookException("Hook '$name' is not registered in kite.yaml (known: ${hooks.keys.sorted()})")
        val resolvedParams = params.mapValues { (_, v) -> (v as? String)?.let(variables::interpolate) ?: v }
        val builder = ProcessBuilder("/bin/sh", "-c", command).directory(workingDir.toFile())
        builder.environment().apply {
            put("KITE_HOOK", name)
            put("KITE_PARAMS", mapper.writeValueAsString(resolvedParams))
            put("KITE_VARS", mapper.writeValueAsString(variables.asMap()))
            resolvedParams.forEach { (k, v) -> put("KITE_PARAM_${envName(k)}", v?.toString() ?: "") }
            variables.asMap().forEach { (k, v) -> put("KITE_VAR_${envName(k)}", v) }
        }
        builder.redirectInput(ProcessBuilder.Redirect.from(File("/dev/null")))
        val process = builder.start()
        val stdout = StringBuilder(); val stderr = StringBuilder()
        val t1 = Thread { stdout.append(process.inputStream.bufferedReader().readText()) }.apply { start() }
        val t2 = Thread { stderr.append(process.errorStream.bufferedReader().readText()) }.apply { start() }
        if (!process.waitFor(timeoutMillis, TimeUnit.MILLISECONDS)) {
            process.destroyForcibly()
            throw HookException("Hook '$name' timed out after ${timeoutMillis / 1000}s")
        }
        t1.join(); t2.join()
        if (process.exitValue() != 0) {
            throw HookException("Hook '$name' exited with ${process.exitValue()}: ${stderr.toString().trim().take(500)}")
        }
        val text = stdout.toString().trim()
        if (text.isEmpty()) return mapper.createObjectNode()
        val json = runCatching { mapper.readTree(text) }.getOrNull()
        if (json == null || !json.isObject) throw HookException("Hook '$name' must print a JSON object, got: ${text.take(200)}")
        return json
    }

    private fun matches(actual: JsonNode, expected: Any?): Boolean = when {
        actual.isMissingNode || actual.isNull -> expected == null
        expected is Number && actual.isNumber -> actual.decimalValue().compareTo(java.math.BigDecimal(expected.toString())) == 0
        expected is Number && actual.isTextual -> actual.asText().toBigDecimalOrNull()?.compareTo(java.math.BigDecimal(expected.toString())) == 0
        expected is Boolean -> actual.isBoolean && actual.booleanValue() == expected
        else -> actual.asText() == expected.toString()
    }

    private fun envName(key: String) = key.uppercase().replace(Regex("[^A-Z0-9]"), "_")
}

data class HookOutcome(
    val hook: String,
    val ok: Boolean,
    val message: String,
    /** What the hook printed: its top-level JSON values. For setup hooks these became {{variables}}. */
    val output: Map<String, String> = emptyMap(),
    val durationMillis: Long = 0,
)
