package dev.kite.driver

import java.nio.file.Path

/**
 * The boundary between Kite and a device automation framework (agent-device, Maestro, ...).
 * Swapping frameworks means writing a new implementation of this interface and changing one config line.
 */
interface Driver {
    val name: String
    val capabilities: Capabilities

    /** Connects to (and boots, if needed) the device and returns a session for one test. */
    fun start(device: DeviceSpec, app: AppBuild): Session

    /**
     * Ids of devices the framework still holds for a session (e.g. `emulator-5554`). A device that died mid-test can
     * stay held long after, so a newly started emulator must not take one of these ids.
     */
    fun claimedDevices(): Set<String> = emptySet()
}

/** A connection to one device for one test. Always close it, even when the test fails. */
interface Session : AutoCloseable {
    /** Installs (or reinstalls) the build, which also resets the app's data. */
    fun installApp(build: AppBuild)

    fun launchApp()

    /** Reads the current screen. Refs in the result are valid until the next action. */
    fun readScreen(includeScreenshot: Boolean = true): Screen

    /** Performs one action and waits for the UI to settle. Test-level problems come back as a result, not an exception. */
    fun perform(action: Action): ActionResult

    fun grantPermissions(permissions: Set<Permission>)

    /** Starts a screen recording, or returns null when the adapter can't record. */
    fun startRecording(output: Path): Recording?

    /** Starts capturing the app's device logs (logcat on Android, the system log on iOS). Does nothing when the adapter can't. */
    fun startLogs() {}

    /** Adds a marker line to the device logs, so a step can be found in them. */
    fun markLogs(message: String) {}

    /** Stops capturing and returns the log file, or null when nothing was captured. */
    fun stopLogs(): Path? = null

    override fun close()
}

interface Recording {
    /** Stops recording and returns the video files (long Android recordings can be split into chunks). */
    fun stop(): List<Path>
}

data class DeviceSpec(
    val platform: Platform,
    /** Emulator/simulator name, or null for the adapter's default. */
    val name: String? = null,
    /** A running device's id (e.g. emulator-5556). When set it selects the device instead of [name]. */
    val serial: String? = null,
)

data class AppBuild(
    /** Android package name or iOS bundle id. */
    val appId: String,
    /** APK or simulator .app. Null when the app is already installed. */
    val path: Path? = null,
)

/** What an adapter supports, so Kite can skip or adapt instead of crashing. */
data class Capabilities(
    val platforms: Set<Platform>,
    val physicalDevices: Boolean,
    val videoRecording: Boolean,
    val screenshots: Boolean,
    val webViews: Boolean,
)

sealed interface ActionResult {
    data object Done : ActionResult
    /** The ref no longer exists (the screen changed). The executor reads the screen again and retries. */
    data class ElementNotFound(val ref: ElementRef) : ActionResult
    /** The action was refused or had no effect. This is a test-level outcome for the verdict to judge. */
    data class Failed(val reason: String) : ActionResult
}

/** An infrastructure problem (device gone, tool crashed). Reported as an infra error, never as a failed test. */
class DriverException(message: String, cause: Throwable? = null) : Exception(message, cause)
