package dev.kite.driver.agentdevice

import java.io.File
import java.util.concurrent.TimeUnit

data class CommandResult(val exitCode: Int, val stdout: String, val stderr: String)

/** Runs a command line. Behind an interface so the adapter can be unit-tested without a device. */
fun interface CommandRunner {
    fun run(command: List<String>, timeoutMillis: Long): CommandResult
}

class ProcessCommandRunner(private val workingDir: File? = null) : CommandRunner {
    override fun run(command: List<String>, timeoutMillis: Long): CommandResult {
        val process = ProcessBuilder(command)
            .apply { workingDir?.let { directory(it) } }
            .redirectInput(ProcessBuilder.Redirect.from(File(if (System.getProperty("os.name").startsWith("Windows")) "NUL" else "/dev/null")))
            .start()
        // Read both streams on their own threads so a full pipe can never block the process.
        val stdout = StringBuilder()
        val stderr = StringBuilder()
        val outThread = Thread { stdout.append(process.inputStream.bufferedReader().readText()) }.apply { start() }
        val errThread = Thread { stderr.append(process.errorStream.bufferedReader().readText()) }.apply { start() }
        if (!process.waitFor(timeoutMillis, TimeUnit.MILLISECONDS)) {
            process.destroyForcibly()
            outThread.join(1_000); errThread.join(1_000)
            return CommandResult(TIMEOUT_EXIT_CODE, stdout.toString(), "Timed out after ${timeoutMillis}ms: ${command.joinToString(" ")}")
        }
        outThread.join(); errThread.join()
        return CommandResult(process.exitValue(), stdout.toString(), stderr.toString())
    }

    companion object {
        const val TIMEOUT_EXIT_CODE = 124
    }
}
