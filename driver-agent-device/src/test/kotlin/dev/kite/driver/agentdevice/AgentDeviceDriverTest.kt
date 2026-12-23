package dev.kite.driver.agentdevice

import dev.kite.driver.Action
import dev.kite.driver.ActionResult
import dev.kite.driver.AppBuild
import dev.kite.driver.DeviceSpec
import dev.kite.driver.DriverException
import dev.kite.driver.ElementRef
import dev.kite.driver.Platform
import dev.kite.driver.Role
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class AgentDeviceDriverTest {

    /** Answers agent-device commands with canned JSON and remembers what was called. */
    private class ScriptedRunner(private val responses: Map<String, String>) : CommandRunner {
        val calls = mutableListOf<List<String>>()
        override fun run(command: List<String>, timeoutMillis: Long): CommandResult {
            calls += command
            val body = responses[command[1]] ?: """{"success": true, "data": {}}"""
            return CommandResult(0, body, "")
        }
    }

    private fun session(runner: CommandRunner) =
        AgentDeviceDriver(runner = runner).start(DeviceSpec(Platform.ANDROID, "Pixel_8"), AppBuild("com.example.app"))

    @Test
    fun `snapshot nodes become Kite elements with @refs, roles and test ids`() {
        val runner = ScriptedRunner(mapOf(
            "snapshot" to """{"success": true, "data": {"nodes": [
                {"index": 1, "ref": "e1", "kind": "button", "label": "Continue", "identifier": "continue_button", "rect": {"x":0,"y":0,"width":100,"height":40}},
                {"index": 2, "ref": "e2", "type": "android.widget.EditText", "editable": true, "value": "+9715", "identifier": "phone_input", "rect": {"x":0,"y":50,"width":100,"height":40}},
                {"index": 3, "label": "Welcome"},
                {"index": 4, "ref": "e4", "kind": "text", "label": "7:09", "systemBar": "status"},
                {"index": 5, "ref": "e5", "kind": "group"},
                {"index": 6, "ref": "e6", "kind": "group", "hittable": true}
            ]}}""",
        ))
        val screen = session(runner).readScreen(includeScreenshot = false)

        assertEquals("system bars and empty containers are dropped; unlabeled tappable ones stay", 4, screen.elements.size)
        val button = screen.elements[0]
        assertEquals(ElementRef("@e1"), button.ref)
        assertEquals(Role.BUTTON, button.role)
        assertEquals("continue_button", button.testId)
        assertEquals(Role.TEXT_FIELD, screen.elements[1].role)
        assertTrue("nodes without a ref are kept as context", screen.elements[2].ref.value.startsWith("~"))
        assertTrue(runner.calls.single().containsAll(listOf("snapshot", "--json", "--session")))
        assertTrue("-i would hide plain text", "-i" !in runner.calls.single())
    }

    @Test
    fun `a list with more content below tells the models to scroll`() {
        val runner = ScriptedRunner(mapOf(
            "snapshot" to """{"success": true, "data": {"nodes": [
                {"index": 1, "ref": "e1", "type": "androidx.compose.ui.platform.ComposeView", "scrollable": true, "hiddenContentBelow": true},
                {"index": 2, "ref": "e2", "kind": "text", "label": "Bubble Sort"}
            ]}}""",
        ))
        val screen = session(runner).readScreen(includeScreenshot = false)

        assertTrue(screen.hiddenContentBelow)
        assertTrue(screen.render().endsWith("(More content below: scroll to reveal it.)"))
        val plain = session(ScriptedRunner(mapOf("snapshot" to """{"success": true, "data": {"nodes": [{"index": 1, "ref": "e1", "kind": "text", "label": "Hi"}]}}"""))).readScreen(false)
        assertTrue("no hint when nothing is hidden", "More content" !in plain.render())
    }

    @Test
    fun `actions map to agent-device commands with settle`() {
        val runner = ScriptedRunner(emptyMap())
        val s = session(runner)
        s.perform(Action.Tap(ElementRef("@e3")))
        s.perform(Action.TypeText(ElementRef("@e7"), "200"))
        assertEquals(listOf("press", "@e3", "--settle"), runner.calls[0].subList(1, 4))
        assertEquals(listOf("fill", "@e7", "200", "--settle"), runner.calls[1].subList(1, 5))
    }

    @Test
    fun `a stale ref is a test-level result, a lost device is an infra error`() {
        val stale = ScriptedRunner(mapOf("press" to """{"success": false, "error": {"code": "COMMAND_FAILED", "message": "ref is stale", "details": {"reason": "stale_ref"}}}"""))
        assertEquals(ActionResult.ElementNotFound(ElementRef("@e3")), session(stale).perform(Action.Tap(ElementRef("@e3"))))

        val gone = ScriptedRunner(mapOf("press" to """{"success": false, "error": {"code": "DEVICE_NOT_FOUND", "message": "emulator went away"}}"""))
        assertThrows(DriverException::class.java) { session(gone).perform(Action.Tap(ElementRef("@e3"))) }
    }

    @Test
    fun `output that isn't JSON is an infra error`() {
        val broken = CommandRunner { _, _ -> CommandResult(127, "", "agent-device: command not found") }
        assertThrows(DriverException::class.java) { session(broken).readScreen(false) }
    }

    @Test
    fun `a serial replaces the device name`() {
        val runner = ScriptedRunner(emptyMap())
        AgentDeviceDriver(runner = runner)
            .start(DeviceSpec(Platform.ANDROID, "Pixel_8", serial = "emulator-5556"), AppBuild("com.example.app"))
            .launchApp()
        val open = runner.calls.single { it[1] == "open" }
        assertEquals("emulator-5556", open[open.indexOf("--serial") + 1])
        assertTrue("--device" !in open)
    }

    @Test
    fun `devices claimed by live and by dead sessions are both reported, so a new emulator avoids their ids`() {
        // agent-device hides claims whose owner died unless asked with --stale; those are the ones a crash leaves behind.
        val runner = CommandRunner { command, _ ->
            val id = if ("--stale" in command) "emulator-5554" else "emulator-5560"
            CommandResult(0, """{"success": true, "data": {"claims": [{"device": {"id": "$id"}}], "hiddenStaleClaims": 1}}""", "")
        }
        assertEquals(setOf("emulator-5554", "emulator-5560"), AgentDeviceDriver(runner = runner).claimedDevices())
    }

    @Test
    fun `no claims are reported when agent-device cannot be asked`() {
        val broken = CommandRunner { _, _ -> CommandResult(127, "", "agent-device: command not found") }
        assertEquals(emptySet<String>(), AgentDeviceDriver(runner = broken).claimedDevices())
    }
}
