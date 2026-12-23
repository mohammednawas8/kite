package dev.kite.driver

import java.time.Instant

/**
 * Kite's own view of a screen. Adapters translate their framework's output into these types,
 * and nothing outside the driver modules ever sees a framework type.
 */
class Screen(
    val elements: List<Element>,
    /** PNG bytes when the adapter captured a screenshot. */
    val screenshot: ByteArray?,
    val capturedAt: Instant = Instant.now(),
    /** A scrollable area on screen has more content above or below that scrolling would reveal. */
    val hiddenContentAbove: Boolean = false,
    val hiddenContentBelow: Boolean = false,
) {
    fun find(ref: ElementRef): Element? = elements.firstOrNull { it.ref == ref }

    /** Visible text on the screen, for scoring and stuck detection. */
    fun visibleText(): List<String> = elements.filter { it.visible }.mapNotNull { it.text?.takeIf(String::isNotBlank) }

    /** Order-independent fingerprint of what is on screen, used to notice when the agent is stuck. */
    fun signature(): String = elements.filter { it.visible }
        .map { "${it.role}|${it.testId}|${it.text}|${it.state}" }
        .sorted()
        .joinToString("\n")
        // The picture too: a passcode pad fills its dots without changing a single element.
        .let { it.hashCode() * 31 + (screenshot?.contentHashCode() ?: 0) }
        .toString(16)

    /** Compact text form used in model prompts: one line per actionable or text element. */
    fun render(maxElements: Int = 120): String = elements
        .filter { it.visible }
        .take(maxElements)
        .joinToString("\n") { it.describe() } + scrollHint()

    private fun scrollHint(): String {
        val sides = listOfNotNull("below".takeIf { hiddenContentBelow }, "above".takeIf { hiddenContentAbove })
        return if (sides.isEmpty()) "" else "\n(More content ${sides.joinToString(" and ")}: scroll to reveal it.)"
    }
}

data class Element(
    /** Adapter-specific address, valid only for the screen it came from. */
    val ref: ElementRef,
    val role: Role,
    val text: String?,
    /** Compose testTag / Android resource id / iOS accessibilityIdentifier. The stable way to find an element. */
    val testId: String?,
    val bounds: Rect?,
    val enabled: Boolean = true,
    val visible: Boolean = true,
    val editable: Boolean = false,
    /** "checked", "unchecked" or "selected" when the framework reports it; text-only models can't see a tick otherwise. */
    val state: String? = null,
) {
    /** Stable key that survives a framework swap: store this in plans and replay logs, never the ref. */
    val stableKey: String get() = testId?.let { "id:$it" } ?: "${role.name.lowercase()}:${text.orEmpty()}"

    fun describe(): String = buildString {
        append('[').append(ref.value).append("] ").append(role.name)
        text?.takeIf { it.isNotBlank() }?.let { append(" \"").append(it.replace('\n', ' ').take(80)).append('"') }
        testId?.let { append(" id=").append(it) }
        if (editable) append(" editable")
        state?.let { append(' ').append(it) }
        if (!enabled) append(" disabled")
    }
}

@JvmInline
value class ElementRef(val value: String)

enum class Role { BUTTON, TEXT_FIELD, TEXT, IMAGE, SWITCH, CHECKBOX, LINK, LIST, TAB, OTHER }

data class Rect(val x: Double, val y: Double, val width: Double, val height: Double)

enum class Platform { ANDROID, IOS;
    companion object {
        fun parse(value: String): Platform = entries.firstOrNull { it.name.equals(value, ignoreCase = true) }
            ?: throw IllegalArgumentException("Unknown platform '$value' (use android or ios)")
    }
}

enum class Direction { UP, DOWN, LEFT, RIGHT }

enum class Key { BACK, ENTER }

enum class Permission { CAMERA, LOCATION, NOTIFICATIONS, CONTACTS, PHOTOS, MICROPHONE }

/** Everything Kite can ask a device to do. Adapters map these to their framework's commands. */
sealed interface Action {
    /** [more] are further keys on the same screen tapped right after [target] in one go, e.g. the other digits of a passcode. */
    data class Tap(val target: ElementRef, val more: List<ElementRef> = emptyList()) : Action
    data class TypeText(val target: ElementRef, val text: String) : Action
    data class Scroll(val direction: Direction) : Action
    data class PressKey(val key: Key) : Action
    data class OpenLink(val url: String) : Action
    data object HideKeyboard : Action
    data class Wait(val millis: Long) : Action

    fun describe(screen: Screen? = null): String {
        fun target(ref: ElementRef) = screen?.find(ref)?.describe() ?: ref.value
        return when (this) {
            is Tap -> "tap ${target(target)}" + more.joinToString("") { ", then ${target(it)}" }
            is TypeText -> "type \"$text\" into ${target(target)}"
            is Scroll -> "scroll ${direction.name.lowercase()}"
            is PressKey -> "press ${key.name.lowercase()}"
            is OpenLink -> "open $url"
            HideKeyboard -> "hide keyboard"
            is Wait -> "wait ${millis}ms"
        }
    }
}
