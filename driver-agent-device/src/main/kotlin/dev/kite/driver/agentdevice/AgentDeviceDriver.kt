package dev.kite.driver.agentdevice

import com.fasterxml.jackson.databind.JsonNode
import com.fasterxml.jackson.databind.ObjectMapper
import dev.kite.driver.Action
import dev.kite.driver.ActionResult
import dev.kite.driver.AppBuild
import dev.kite.driver.Capabilities
import dev.kite.driver.DeviceSpec
import dev.kite.driver.Direction
import dev.kite.driver.Driver
import dev.kite.driver.DriverException
import dev.kite.driver.Element
import dev.kite.driver.ElementRef
import dev.kite.driver.Key
import dev.kite.driver.Permission
import dev.kite.driver.Platform
import dev.kite.driver.Recording
import dev.kite.driver.Rect
import dev.kite.driver.Role
import dev.kite.driver.Screen
import dev.kite.driver.Session
import java.nio.file.Files
import java.nio.file.Path
import java.util.UUID
import kotlin.io.path.exists

/**
 * Driver backed by Callstack's agent-device CLI (https://github.com/callstack/agent-device).
 * Every call runs `agent-device <command> --session <name> --json` and parses the
 * `{ "success": ..., "data": ... }` envelope. Requires Node.js 22.12+ and `npm i -g agent-device`.
 */
class AgentDeviceDriver(
    private val binary: String = "agent-device",
    private val runner: CommandRunner = ProcessCommandRunner(),
    private val commandTimeoutMillis: Long = 120_000,
) : Driver {

    override val name = "agent-device"

    override val capabilities = Capabilities(
        platforms = setOf(Platform.ANDROID, Platform.IOS),
        physicalDevices = true,
        videoRecording = true,
        screenshots = true,
        webViews = true,
    )

    /** Best effort: no answer means nothing to avoid. Claims whose owner died are only listed with `--stale`. */
    override fun claimedDevices(): Set<String> = listOf(emptyList(), listOf("--stale")).flatMap { extra ->
        runCatching {
            val out = runner.run(listOf(binary, "device", "status") + extra + "--json", commandTimeoutMillis).stdout
            ObjectMapper().readTree(out).path("data").path("claims").mapNotNull { it.path("device").path("id").textValue() }
        }.getOrDefault(emptyList())
    }.toSet()

    override fun start(device: DeviceSpec, app: AppBuild): Session =
        AgentDeviceSession(binary, runner, commandTimeoutMillis, device, app, "kite-${UUID.randomUUID().toString().take(8)}")
}

internal class AgentDeviceSession(
    private val binary: String,
    private val runner: CommandRunner,
    private val timeoutMillis: Long,
    private val device: DeviceSpec,
    private val app: AppBuild,
    private val sessionName: String,
) : Session {

    private val mapper = ObjectMapper()
    private var opened = false

    override fun installApp(build: AppBuild) {
        val path = build.path ?: return
        if (!path.exists()) throw DriverException("App build not found: $path")
        // `reinstall` uninstalls first; plain `install` keeps the app's saved data, so tests would leak state into each other.
        call(listOf("reinstall", build.appId, path.toString()), selectDevice = true)
    }

    override fun launchApp() {
        call(listOf("settings", "animations", "off"), selectDevice = true, failOnError = false)
        call(listOf("open", app.appId, "--relaunch", "--no-snapshot"), selectDevice = true)
        opened = true
    }

    override fun readScreen(includeScreenshot: Boolean): Screen {
        // The full tree, not `-i` (interactive only): plain text is what tells the models whether a step worked.
        val data = call(listOf("snapshot"))
        val nodes = data.path("nodes")
        if (!nodes.isArray) throw DriverException("agent-device snapshot returned no nodes")
        val elements = nodes.mapNotNull { toElement(it) }
        val screenshot = if (includeScreenshot) takeScreenshot() else null
        fun anyNode(flag: String) = nodes.any { it.path(flag).asBoolean(false) }
        return Screen(elements, screenshot, hiddenContentAbove = anyNode("hiddenContentAbove"), hiddenContentBelow = anyNode("hiddenContentBelow"))
    }

    override fun perform(action: Action): ActionResult {
        val args: List<String> = when (action) {
            is Action.Tap -> listOf("press", (listOf(action.target) + action.more).joinToString(",") { it.value }, "--settle")
            is Action.TypeText -> listOf("fill", action.target.value, action.text, "--settle")
            is Action.Scroll -> listOf("scroll", action.direction.cliName(), "--settle")
            is Action.PressKey -> when (action.key) {
                Key.BACK -> listOf("back", "--settle")
                Key.ENTER -> listOf("keyboard", "enter")
            }
            is Action.OpenLink -> listOf("open", action.url)
            Action.HideKeyboard -> listOf("keyboard", "dismiss")
            is Action.Wait -> {
                Thread.sleep(action.millis)
                return ActionResult.Done
            }
        }
        val response = runCommand(args, selectDevice = false)
        if (response.success) return ActionResult.Done
        val target = (action as? Action.Tap)?.target ?: (action as? Action.TypeText)?.target
        return when {
            response.isInfraError -> throw DriverException("agent-device ${args.first()} failed: ${response.message}")
            target != null && response.isMissingTarget -> ActionResult.ElementNotFound(target)
            else -> ActionResult.Failed(response.message)
        }
    }

    override fun grantPermissions(permissions: Set<Permission>) {
        permissions.forEach { permission ->
            call(listOf("settings", "permission", "grant", permission.cliName()), failOnError = false)
        }
    }

    override fun startRecording(output: Path): Recording? {
        Files.createDirectories(output.parent)
        val response = runCommand(listOf("record", "start", output.toString()), selectDevice = false)
        if (!response.success) return null // Recording is evidence, not a reason to fail the test.
        return object : Recording {
            override fun stop(): List<Path> {
                val stopped = runCommand(listOf("record", "stop", output.toString()), selectDevice = false)
                val artifacts = stopped.data.path("artifacts").mapNotNull { a -> a.path("path").textValue()?.let { Path.of(it) } }
                return (artifacts + output).distinct().filter { it.exists() }
            }
        }
    }

    private var logFile: Path? = null

    override fun startLogs() {
        logFile = call(listOf("logs", "start"), failOnError = false).path("path").textValue()?.let { Path.of(it) }
    }

    override fun markLogs(message: String) {
        if (logFile != null) call(listOf("logs", "mark", message), failOnError = false)
    }

    override fun stopLogs(): Path? {
        val file = logFile ?: return null
        call(listOf("logs", "stop"), failOnError = false)
        logFile = null
        return file.takeIf { it.exists() }
    }

    override fun close() {
        if (opened) runCommand(listOf("close"), selectDevice = false)
        opened = false
    }

    // ---- helpers -------------------------------------------------------------------------------

    private fun takeScreenshot(): ByteArray? {
        val file = Files.createTempFile("kite-shot-", ".png")
        return try {
            val response = runCommand(listOf("screenshot", file.toString()), selectDevice = false)
            if (response.success && Files.size(file) > 0) Files.readAllBytes(file) else null
        } finally {
            Files.deleteIfExists(file)
        }
    }

    private fun call(args: List<String>, selectDevice: Boolean = false, failOnError: Boolean = true): JsonNode {
        val response = runCommand(args, selectDevice)
        if (!response.success && failOnError) {
            throw DriverException("agent-device ${args.first()} failed: ${response.message}")
        }
        return response.data
    }

    private fun runCommand(args: List<String>, selectDevice: Boolean): Response {
        val command = buildList {
            add(binary); addAll(args)
            add("--session"); add(sessionName)
            if (selectDevice) {
                add("--platform"); add(if (device.platform == Platform.IOS) "ios" else "android")
                device.serial?.let { add("--serial"); add(it) } ?: device.name?.let { add("--device"); add(it) }
            }
            add("--json")
        }
        val result = try {
            runner.run(command, timeoutMillis)
        } catch (e: Exception) {
            throw DriverException("Could not run '$binary'. Is agent-device installed (npm i -g agent-device)?", e)
        }
        return parse(result, args.first())
    }

    internal fun parse(result: CommandResult, command: String): Response {
        val json = result.stdout.trim().takeIf { it.startsWith("{") }?.let {
            runCatching { mapper.readTree(it) }.getOrNull()
        } ?: throw DriverException(
            "agent-device $command produced no JSON (exit ${result.exitCode}): ${result.stderr.ifBlank { result.stdout }.take(500)}",
        )
        val success = json.path("success").asBoolean(false)
        val error = json.path("error")
        return Response(
            success = success,
            data = json.path("data"),
            code = error.path("code").asText(""),
            reason = error.path("details").path("reason").asText(""),
            message = error.path("message").asText(result.stderr.ifBlank { "unknown error" }),
        )
    }

    private fun toElement(node: JsonNode): Element? {
        val ref = node.path("ref").textValue()
        val label = node.path("label").textValue() ?: node.path("text").textValue()?.takeIf { it.isNotEmpty() }
        val value = node.path("value").textValue()
        val text = label ?: value
        val identifier = node.path("identifier").textValue()
        // Nodes with no ref can't be acted on, but their text still tells the model what's on screen.
        if (ref == null && text.isNullOrBlank()) return null
        // The status/navigation bar and empty layout containers are noise in a prompt.
        if (node.hasNonNull("systemBar")) return null
        val editableNode = node.path("editable").asBoolean(false)
        if (text.isNullOrBlank() && identifier == null && !editableNode && !node.path("hittable").asBoolean(false)) return null
        val rect = node.path("rect").takeIf { it.isObject }?.let {
            Rect(it.path("x").asDouble(), it.path("y").asDouble(), it.path("width").asDouble(), it.path("height").asDouble())
        }
        val editable = node.path("editable").asBoolean(false)
        return Element(
            ref = ElementRef(ref?.let { if (it.startsWith("@")) it else "@$it" } ?: "~${node.path("index").asInt()}"),
            role = roleOf(node, editable),
            text = text,
            testId = identifier,
            bounds = rect,
            enabled = node.path("enabled").asBoolean(true),
            visible = rect == null || (rect.width > 0 && rect.height > 0),
            editable = editable,
            state = when {
                node.path("checked").isBoolean -> if (node.path("checked").asBoolean()) "checked" else "unchecked"
                node.path("selected").asBoolean(false) -> "selected"
                else -> null
            },
        )
    }

    private fun roleOf(node: JsonNode, editable: Boolean): Role {
        if (editable) return Role.TEXT_FIELD
        val hint = listOf("kind", "role", "type").joinToString(" ") { node.path(it).asText("") }.lowercase()
        return when {
            "button" in hint -> Role.BUTTON
            listOf("textfield", "text-field", "edittext", "input", "search").any { it in hint } -> Role.TEXT_FIELD
            "switch" in hint || "toggle" in hint -> Role.SWITCH
            "checkbox" in hint -> Role.CHECKBOX
            "link" in hint -> Role.LINK
            "tab" in hint -> Role.TAB
            "image" in hint || "icon" in hint -> Role.IMAGE
            listOf("list", "cell", "collection", "recycler").any { it in hint } -> Role.LIST
            "text" in hint || "label" in hint -> Role.TEXT
            else -> Role.OTHER
        }
    }

    private fun Direction.cliName() = name.lowercase()

    private fun Permission.cliName() = when (this) {
        Permission.CAMERA -> "camera"
        Permission.LOCATION -> "location"
        Permission.NOTIFICATIONS -> "notifications"
        Permission.CONTACTS -> "contacts"
        Permission.PHOTOS -> "photos"
        Permission.MICROPHONE -> "microphone"
    }

    internal data class Response(
        val success: Boolean,
        val data: JsonNode,
        val code: String,
        val reason: String,
        val message: String,
    ) {
        private val all get() = "$code $reason $message".lowercase()

        /** The device or tool is broken: report an infra error rather than a failed test. */
        val isInfraError: Boolean
            get() = !success && listOf("device_not_found", "device_in_use", "session_not_found", "daemon", "unauthorized").any { it in all }

        /** The target ref went stale or doesn't exist on the current screen. */
        val isMissingTarget: Boolean
            get() = !success && listOf("stale", "not_found", "not found", "no element", "ref").any { it in all }
    }
}
