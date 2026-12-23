package dev.kite.spec

import org.yaml.snakeyaml.LoaderOptions
import org.yaml.snakeyaml.Yaml
import org.yaml.snakeyaml.constructor.SafeConstructor
import java.nio.file.Files
import java.nio.file.Path
import kotlin.io.path.extension
import kotlin.io.path.name
import kotlin.io.path.readText

class SpecException(message: String) : Exception(message)

/** Reads and validates test files. Plan files (`*.plan.yaml`) are skipped. */
object SpecLoader {

    fun loadAll(dir: Path): List<TestSpec> {
        if (!Files.isDirectory(dir)) throw SpecException("Tests folder not found: $dir")
        Files.walk(dir).use { paths ->
            return paths
                .filter { Files.isRegularFile(it) && it.extension in setOf("yaml", "yml") && !it.name.contains(".plan.") }
                .sorted()
                .map { load(it) }
                .toList()
        }
    }

    fun load(file: Path): TestSpec = parse(file.readText(), file)

    fun parse(yaml: String, source: Path? = null): TestSpec {
        val where = source?.toString() ?: "<inline>"
        val root = Yamls.parseMap(yaml, where)

        val key = root.string("key") ?: throw SpecException("$where: 'key' is required")
        val instructions = root.string("instructions")?.trim()
        if (instructions.isNullOrEmpty()) throw SpecException("$where: 'instructions' is required")

        return TestSpec(
            key = key,
            name = root.string("name") ?: key,
            labels = root.list("labels").map { it.toString() },
            priority = root.string("priority")?.let { parsePriority(it, where) } ?: Priority.NORMAL,
            timeoutMillis = root.string("timeout")?.let { Durations.parseMillis(it, where) } ?: DEFAULT_TIMEOUT_MILLIS,
            setupHooks = parseHooks(root.list("setup_hooks"), where),
            teardownHooks = parseHooks(root.list("teardown_hooks"), where),
            instructions = instructions,
            checks = parseChecks(root.list("checks"), where),
            source = source,
        )
    }

    private fun parsePriority(value: String, where: String): Priority =
        Priority.entries.firstOrNull { it.name.equals(value, ignoreCase = true) }
            ?: throw SpecException("$where: priority must be high, normal or low, not '$value'")

    /** A hook entry is either a bare name (`- create-user`) or a one-key map (`- topup-balance: {amount: 500}`). */
    internal fun parseHooks(entries: List<Any?>, where: String): List<HookCall> = entries.map { entry ->
        when (entry) {
            is String -> HookCall(entry)
            is Map<*, *> -> {
                if (entry.size != 1) throw SpecException("$where: a hook entry must have exactly one name, got ${entry.keys}")
                val (name, params) = entry.entries.first()
                HookCall(name.toString(), (params as? Map<*, *>)?.stringKeys() ?: emptyMap())
            }
            else -> throw SpecException("$where: unsupported hook entry '$entry'")
        }
    }

    private fun parseChecks(entries: List<Any?>, where: String): List<Check> = entries.map { entry ->
        val map = (entry as? Map<*, *>)?.stringKeys() ?: throw SpecException("$where: a check must be a map with 'hook' and 'expect'")
        val hook = map["hook"]?.toString() ?: throw SpecException("$where: a check needs a 'hook'")
        val expect = (map["expect"] as? Map<*, *>)?.stringKeys() ?: throw SpecException("$where: check '$hook' needs an 'expect' map")
        val params = (map["params"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
        Check(hook, params, expect)
    }

    const val DEFAULT_TIMEOUT_MILLIS = 5 * 60_000L
}

internal object Yamls {
    fun parseMap(yaml: String, where: String): Map<String, Any?> {
        val loaded = try {
            Yaml(SafeConstructor(LoaderOptions())).load<Any?>(yaml)
        } catch (e: Exception) {
            throw SpecException("$where: invalid YAML (${e.message?.lineSequence()?.firstOrNull()})")
        }
        return (loaded as? Map<*, *>)?.stringKeys() ?: throw SpecException("$where: expected a YAML map at the top level")
    }

    fun dump(value: Any?): String = Yaml(
        org.yaml.snakeyaml.DumperOptions().apply {
            defaultFlowStyle = org.yaml.snakeyaml.DumperOptions.FlowStyle.BLOCK
            width = 200
            indent = 2
            indicatorIndent = 0
        },
    ).dump(value)
}

internal fun Map<*, *>.stringKeys(): Map<String, Any?> = entries.associate { it.key.toString() to it.value }
internal fun Map<String, Any?>.string(key: String): String? = this[key]?.toString()
internal fun Map<String, Any?>.list(key: String): List<Any?> = when (val v = this[key]) {
    null -> emptyList()
    is List<*> -> v
    else -> listOf(v)
}

object Durations {
    private val pattern = Regex("""^(\d+)\s*(ms|s|m|h)?$""")

    /** Parses "300ms", "30s", "5m", "1h" or a bare number of seconds. */
    fun parseMillis(value: String, where: String = "<inline>"): Long {
        val match = pattern.matchEntire(value.trim()) ?: throw SpecException("$where: invalid duration '$value' (use e.g. 30s, 5m)")
        val n = match.groupValues[1].toLong()
        return when (match.groupValues[2]) {
            "ms" -> n
            "", "s" -> n * 1_000
            "m" -> n * 60_000
            "h" -> n * 3_600_000
            else -> error("unreachable")
        }
    }
}
