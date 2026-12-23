package dev.kite.spec

import java.nio.file.Path

/** One test case, loaded from a YAML file in the Autosana-compatible format plus Kite's optional fields. */
data class TestSpec(
    val key: String,
    val name: String,
    val labels: List<String>,
    val priority: Priority,
    val timeoutMillis: Long,
    val setupHooks: List<HookCall>,
    val teardownHooks: List<HookCall>,
    val instructions: String,
    val checks: List<Check>,
    val source: Path?,
) {
    /** Platforms this test runs on, taken from its labels ("android", "ios"). */
    val platforms: Set<String>
        get() = labels.map { it.lowercase() }.filter { it in KNOWN_PLATFORMS }.toSet()

    fun hasLabel(label: String): Boolean = labels.any { it.equals(label, ignoreCase = true) }

    companion object {
        val KNOWN_PLATFORMS = setOf("android", "ios")
    }
}

enum class Priority { HIGH, NORMAL, LOW }

/** A named hook with optional parameters, such as `topup-balance: { amount: 500 }`. */
data class HookCall(val name: String, val params: Map<String, Any?> = emptyMap())

/** A backend check: run [hook], then compare its JSON output against [expect]. */
data class Check(
    val hook: String,
    val params: Map<String, Any?> = emptyMap(),
    val expect: Map<String, Any?>,
)

/** The outcome of one backend check. */
data class CheckResult(
    val hook: String,
    val passed: Boolean,
    val mismatches: List<String>,
    val actual: Map<String, Any?>,
)
