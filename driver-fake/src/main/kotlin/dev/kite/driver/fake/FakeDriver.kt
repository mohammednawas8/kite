package dev.kite.driver.fake

import dev.kite.driver.Action
import dev.kite.driver.ActionResult
import dev.kite.driver.AppBuild
import dev.kite.driver.Capabilities
import dev.kite.driver.DeviceSpec
import dev.kite.driver.Driver
import dev.kite.driver.Element
import dev.kite.driver.ElementRef
import dev.kite.driver.Key
import dev.kite.driver.Permission
import dev.kite.driver.Platform
import dev.kite.driver.Recording
import dev.kite.driver.Role
import dev.kite.driver.Screen
import dev.kite.driver.Session
import java.nio.file.Path

/**
 * An in-memory app made of screens and transitions. Used by unit tests and by `kite run --driver fake`
 * to try the whole pipeline without an emulator.
 */
class FakeApp(val startScreen: String, val screens: Map<String, FakeScreen>)

class FakeScreen(val elements: List<FakeElement>)

class FakeElement(
    val testId: String,
    val role: Role,
    /** Static text, or a template using {field-id} to show what was typed into another field. */
    val text: String? = null,
    /** Screen to go to when tapped. */
    val goesTo: String? = null,
)

class FakeDriver(private val app: FakeApp = DemoApp.cashout()) : Driver {
    override val name = "fake"
    override val capabilities = Capabilities(
        platforms = setOf(Platform.ANDROID, Platform.IOS),
        physicalDevices = false,
        videoRecording = false,
        screenshots = false,
        webViews = false,
    )

    /** Every action performed across sessions, for assertions in tests. */
    val actionLog = mutableListOf<String>()

    override fun start(device: DeviceSpec, app: AppBuild): Session = FakeSession(this.app, actionLog)
}

private class FakeSession(private val app: FakeApp, private val log: MutableList<String>) : Session {
    private var current = app.startScreen
    private val history = ArrayDeque<String>()
    private val fieldValues = mutableMapOf<String, String>()

    override fun installApp(build: AppBuild) { fieldValues.clear() }
    override fun launchApp() { current = app.startScreen; history.clear() }

    override fun readScreen(includeScreenshot: Boolean): Screen {
        val screen = app.screens[current] ?: error("Fake app has no screen '$current'")
        return Screen(
            elements = screen.elements.mapIndexed { i, e ->
                Element(
                    ref = ElementRef("@e${i + 1}"),
                    role = e.role,
                    text = if (e.role == Role.TEXT_FIELD) fieldValues[e.testId] ?: e.text else e.text?.let(::render),
                    testId = e.testId,
                    bounds = null,
                    editable = e.role == Role.TEXT_FIELD,
                )
            },
            screenshot = null,
        )
    }

    override fun perform(action: Action): ActionResult {
        log += action.describe()
        val screen = app.screens.getValue(current)
        fun element(ref: dev.kite.driver.ElementRef): FakeElement? =
            ref.value.removePrefix("@e").toIntOrNull()?.let { screen.elements.getOrNull(it - 1) }

        return when (action) {
            is Action.Tap -> {
                val target = element(action.target) ?: return ActionResult.ElementNotFound(action.target)
                target.goesTo?.let { history.addLast(current); current = it }
                ActionResult.Done
            }
            is Action.TypeText -> {
                val target = element(action.target) ?: return ActionResult.ElementNotFound(action.target)
                if (target.role != Role.TEXT_FIELD) return ActionResult.Failed("${target.testId} is not a text field")
                fieldValues[target.testId] = action.text
                ActionResult.Done
            }
            is Action.PressKey -> {
                if (action.key == Key.BACK) history.removeLastOrNull()?.let { current = it }
                ActionResult.Done
            }
            else -> ActionResult.Done
        }
    }

    override fun grantPermissions(permissions: Set<Permission>) = Unit
    override fun startRecording(output: Path): Recording? = null
    override fun close() = Unit

    private fun render(template: String) = Regex("""\{([a-z0-9_-]+)}""").replace(template) { fieldValues[it.groupValues[1]] ?: "" }
}

/** A tiny cash-out flow for demos and tests: login, home, cash out, success. */
object DemoApp {
    fun cashout() = FakeApp(
        startScreen = "login",
        screens = mapOf(
            "login" to FakeScreen(listOf(
                FakeElement("title", Role.TEXT, "Welcome to Demo"),
                FakeElement("phone_input", Role.TEXT_FIELD, "Phone number"),
                FakeElement("continue_button", Role.BUTTON, "Continue", goesTo = "home"),
            )),
            "home" to FakeScreen(listOf(
                FakeElement("balance", Role.TEXT, "Balance AED 500"),
                FakeElement("cashout_button", Role.BUTTON, "Cash out", goesTo = "cashout"),
                FakeElement("send_button", Role.BUTTON, "Send money"),
            )),
            "cashout" to FakeScreen(listOf(
                FakeElement("title", Role.TEXT, "Cash out to bank"),
                FakeElement("amount_input", Role.TEXT_FIELD, "Amount"),
                FakeElement("confirm_cashout", Role.BUTTON, "Cash out now", goesTo = "success"),
            )),
            "success" to FakeScreen(listOf(
                FakeElement("success_title", Role.TEXT, "Cash out of AED {amount_input} is on its way"),
                FakeElement("done_button", Role.BUTTON, "Done", goesTo = "home"),
            )),
        ),
    )
}
