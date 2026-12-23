package dev.kite.spec

/** Values produced by setup hooks (e.g. phone_number, user_id) and used as {{name}} in instructions and plans. */
class Variables(initial: Map<String, String> = emptyMap()) {
    private val values = LinkedHashMap(initial)

    fun putAll(more: Map<String, String>) = values.putAll(more)
    fun asMap(): Map<String, String> = values.toMap()
    operator fun get(name: String): String? = values[name]

    /** Replaces every {{name}}. An unknown name is an error, so a typo never reaches the app as literal text. */
    fun interpolate(text: String): String = PLACEHOLDER.replace(text) { match ->
        val name = match.groupValues[1]
        values[name] ?: throw SpecException("Unknown variable {{$name}}. Known: ${values.keys.sorted()}")
    }

    companion object {
        val PLACEHOLDER = Regex("""\{\{\s*([A-Za-z0-9_.-]+)\s*}}""")

        fun namesIn(text: String): Set<String> = PLACEHOLDER.findAll(text).map { it.groupValues[1] }.toSet()
    }
}
