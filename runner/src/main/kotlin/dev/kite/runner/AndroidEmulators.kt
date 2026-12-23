package dev.kite.runner

import dev.kite.driver.DriverException
import java.io.File
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

/**
 * Starts read-only copies of one Android emulator and stops them again, for parallel runs.
 * `-read-only` is what lets several copies of one AVD run together; each copy drops its changes on exit.
 * Only ever stops what it started.
 */
class AndroidEmulators(
    private val avd: String,
    private val headless: Boolean,
    /** Emulator ids that must not be used, asked before every launch (see Driver.claimedDevices). */
    private val avoidSerials: () -> Set<String> = { emptySet() },
) : AutoCloseable {
    private class Copy(val serial: String, val process: Process, val log: File)

    private val copies = mutableListOf<Copy>()
    private var closed = false
    private val shutdownHook = thread(start = false) { close() }

    private val usedPorts = mutableSetOf<Int>()
    private val launchLock = Any()

    /** Boots [count] copies at the same time and returns their ids, e.g. `[emulator-5556, emulator-5558]`. */
    fun start(count: Int): List<String> {
        Runtime.getRuntime().addShutdownHook(shutdownHook) // Ctrl-C must not leave emulators behind.
        try {
            return launch(count)
        } catch (e: Exception) {
            close()
            throw e as? DriverException ?: DriverException("Could not start emulators: ${e.message}", e)
        }
    }

    /**
     * Swaps a copy that crashed or froze for a fresh one and returns the new id. Returns null when [serial] still
     * answers (the problem is not the emulator) or when no replacement could be booted.
     */
    fun replace(serial: String): String? {
        val old = synchronized(copies) { copies.find { it.serial == serial } } ?: return null
        if (old.process.isAlive && exec("adb", "-s", serial, "shell", "getprop", "sys.boot_completed").trim() == "1") return null
        old.process.destroyForcibly()
        synchronized(copies) { copies -= old }
        return runCatching { launch(1).single() }.getOrNull()
    }

    /** One launch at a time, so two workers replacing devices cannot pick the same port. */
    private fun launch(count: Int): List<String> = synchronized(launchLock) {
        val binary = findBinary()
        // Ports already used in this run are skipped too: a crashed copy's id is not reused.
        val ports = freePorts(exec("adb", "devices") + usedPorts.joinToString("") { "\nemulator-$it" } + avoidSerials().joinToString("") { "\n$it" }, count)
        usedPorts += ports
        val launched = ports.map { port ->
            val log = File(System.getProperty("java.io.tmpdir"), "kite-emulator-$port.log")
            // To a file: an unread pipe would fill up and freeze the emulator.
            val process = ProcessBuilder(emulatorCommand(binary, avd, port, headless)).redirectErrorStream(true).redirectOutput(log).start()
            val copy = Copy("emulator-$port", process, log)
            val kept = synchronized(copies) { if (!closed) copies += copy; !closed }
            // Closed while starting (Ctrl-C): nobody else will stop this one.
            if (!kept) { process.destroyForcibly(); throw DriverException("Stopped while starting emulators") }
            copy
        }
        val deadline = System.currentTimeMillis() + BOOT_TIMEOUT_MILLIS
        try {
            launched.forEach { waitForBoot(it, deadline) }
        } catch (e: DriverException) {
            launched.forEach { it.process.destroyForcibly() }
            synchronized(copies) { copies -= launched.toSet() }
            throw e
        }
        launched.map { it.serial }
    }

    private fun waitForBoot(copy: Copy, deadline: Long) {
        while (System.currentTimeMillis() < deadline) {
            if (!copy.process.isAlive) break
            if (runCatching { exec("adb", "-s", copy.serial, "shell", "getprop", "sys.boot_completed") }.getOrNull()?.trim() == "1") return
            Thread.sleep(2000)
        }
        val tail = runCatching { copy.log.readLines().takeLast(20).joinToString("\n") }.getOrDefault("")
        throw DriverException(
            if ("Another emulator instance is running" in tail) "Emulator '$avd' is already open. Close it and run again: parallel runs start their own copies."
            else if (!copy.process.isAlive) "Emulator copy ${copy.serial} of '$avd' stopped while booting. Its log (${copy.log}):\n$tail"
            else "Emulator copy ${copy.serial} of '$avd' did not boot within ${BOOT_TIMEOUT_MILLIS / 1000} s. Its log (${copy.log}):\n$tail",
        )
    }

    /** Synchronized so a Ctrl-C hook that arrives during a close waits for it instead of letting the JVM exit early. */
    @Synchronized
    override fun close() {
        val started = synchronized(copies) { closed = true; copies.toList().also { copies.clear() } }
        started.filter { it.process.isAlive }.forEach { runCatching { exec("adb", "-s", it.serial, "emu", "kill") } }
        started.forEach { if (!it.process.waitFor(10, TimeUnit.SECONDS)) it.process.destroyForcibly() }
        runCatching { Runtime.getRuntime().removeShutdownHook(shutdownHook) } // Throws while the JVM is already shutting down.
    }

    private fun findBinary(): String {
        val candidates = System.getenv("PATH").orEmpty().split(File.pathSeparator).map { File(it, "emulator") } +
            listOfNotNull(System.getenv("ANDROID_HOME"), System.getenv("ANDROID_SDK_ROOT"), System.getProperty("user.home") + "/Library/Android/sdk")
                .map { File(it, "emulator/emulator") }
        return candidates.firstOrNull { it.canExecute() && it.isFile }?.path
            ?: throw DriverException("Android 'emulator' tool not found on PATH or under ANDROID_HOME, ANDROID_SDK_ROOT, ~/Library/Android/sdk")
    }

    private fun exec(vararg command: String): String = runCommand(command.toList(), timeoutSeconds = 30)

    private companion object {
        const val BOOT_TIMEOUT_MILLIS = 180_000L
    }
}

/** Runs a command and returns its output. Output goes through a file so a hung command can be stopped at the timeout. */
internal fun runCommand(command: List<String>, timeoutSeconds: Long): String {
    val out = File.createTempFile("kite-cmd-", ".out")
    try {
        val process = ProcessBuilder(command).redirectErrorStream(true).redirectOutput(out).start()
        if (!process.waitFor(timeoutSeconds, TimeUnit.SECONDS)) process.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
        return out.readText()
    } finally {
        out.delete()
    }
}

/** Free emulator console ports (even, 5554–5682), skipping emulators `adb devices` already lists. */
internal fun freePorts(adbDevicesOutput: String, count: Int): List<Int> {
    val used = Regex("emulator-(\\d+)").findAll(adbDevicesOutput).map { it.groupValues[1].toInt() }.toSet()
    val free = (5554..5682 step 2).filter { it !in used }.take(count)
    if (free.size < count) throw DriverException("Only ${free.size} free emulator ports, $count needed")
    return free
}

internal fun emulatorCommand(binary: String, avd: String, port: Int, headless: Boolean): List<String> =
    listOf(binary, "-avd", avd, "-read-only", "-port", port.toString(), "-no-snapshot-save", "-no-boot-anim") +
        // CI machines have no GPU or sound card.
        if (headless) listOf("-no-window", "-gpu", "swiftshader_indirect", "-noaudio", "-camera-back", "none") else emptyList()
