package dev.kite.recorder

import com.fasterxml.jackson.databind.ObjectMapper
import dev.kite.driver.Recording
import dev.kite.driver.Screen
import dev.kite.driver.Session
import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.StandardOpenOption
import java.time.Instant

/**
 * Records the evidence for one test run under `<runDir>/<testKey>/`:
 *  - steps/NN-before.png, NN-after.png   screenshots around each step
 *  - actions.jsonl                       every action with its element, timing and video offset (for replay)
 *  - screens/NN.txt                      the element list the model saw
 *  - video.mp4                           the screen recording, when the driver supports it
 */
class RunRecorder(val dir: Path, private val clock: () -> Instant = Instant::now) {
    private val mapper = ObjectMapper()
    private val actionsFile = dir.resolve("actions.jsonl")
    private var recording: Recording? = null
    private var videoStartedAt: Instant? = null
    var videoFiles: List<Path> = emptyList()
        private set

    init {
        Files.createDirectories(dir.resolve("steps"))
        Files.createDirectories(dir.resolve("screens"))
    }

    fun startVideo(session: Session, enabled: Boolean) {
        if (!enabled) return
        recording = runCatching { session.startRecording(dir.resolve("video.mp4")) }.getOrNull()
        if (recording != null) videoStartedAt = clock()
    }

    fun stopVideo() {
        videoFiles = runCatching { recording?.stop().orEmpty() }.getOrDefault(emptyList())
        recording = null
        joinVideoParts()
    }

    /**
     * Android stops a screen recording after 180 seconds, so a longer test comes back as several files.
     * Joins them into one video.mp4 with ffmpeg so the report's player and step links cover the whole run.
     * Without ffmpeg the parts are kept and the report shows each one.
     */
    private fun joinVideoParts() {
        val parts = videoFiles.filter { it.fileName.toString().endsWith(".mp4") }
        if (parts.size < 2) return
        val list = dir.resolve("video-parts.txt")
        val joined = dir.resolve("video-joined.mp4")
        runCatching {
            Files.writeString(list, parts.joinToString("\n") { "file '${it.toAbsolutePath().toString().replace("'", "'\\''")}'" })
            val exit = ProcessBuilder("ffmpeg", "-y", "-v", "error", "-f", "concat", "-safe", "0", "-i", list.toString(), "-c", "copy", joined.toString())
                .redirectErrorStream(true).redirectOutput(ProcessBuilder.Redirect.DISCARD).start().waitFor()
            if (exit != 0) error("ffmpeg exited with $exit")
            parts.forEach(Files::deleteIfExists)
            val video = dir.resolve("video.mp4")
            Files.move(joined, video)
            videoFiles = listOf(video) + videoFiles.filterNot { it in parts }
        }
        Files.deleteIfExists(list); Files.deleteIfExists(joined)
    }

    /** Seconds since the video started, so the report can jump to the moment a step began. */
    fun videoOffsetSeconds(): Double? = videoStartedAt?.let { (clock().toEpochMilli() - it.toEpochMilli()) / 1000.0 }

    /** Saves a screenshot and the element list; returns the screenshot path relative to [dir], or null if there was none. */
    fun saveScreen(stepIndex: Int, phase: String, screen: Screen): String? {
        val name = "%02d-%s".format(stepIndex, phase)
        Files.writeString(dir.resolve("screens/$name.txt"), screen.render(maxElements = 500))
        val png = screen.screenshot ?: return null
        Files.write(dir.resolve("steps/$name.png"), png)
        return "steps/$name.png"
    }

    /** One timestamped line in run.log, shown in the report's Logs tab. Never pass secrets here. */
    fun log(message: String) {
        val time = java.time.LocalTime.ofInstant(clock(), java.time.ZoneId.systemDefault()).truncatedTo(java.time.temporal.ChronoUnit.MILLIS)
        Files.writeString(dir.resolve("run.log"), "$time  $message\n", StandardOpenOption.CREATE, StandardOpenOption.APPEND)
    }

    /** Runs [block], logs what it was and how long it took, and returns its result. */
    inline fun <T> timed(what: String, describe: (T) -> String = { "" }, block: () -> T): T {
        val started = System.currentTimeMillis()
        val result = try {
            block()
        } catch (e: Exception) {
            log("$what FAILED after ${System.currentTimeMillis() - started} ms: ${e.message}")
            throw e
        }
        log("$what ${describe(result)} (${System.currentTimeMillis() - started} ms)".replace("  ", " "))
        return result
    }

    fun logAction(entry: ActionLogEntry) {
        Files.writeString(
            actionsFile,
            mapper.writeValueAsString(entry) + "\n",
            StandardOpenOption.CREATE, StandardOpenOption.APPEND,
        )
    }
}

/** One line of actions.jsonl. Elements are stored by stable key (test id or role+text), never by ref. */
data class ActionLogEntry(
    val step: Int,
    val action: String,
    val elementKey: String?,
    val text: String?,
    val result: String,
    val model: String?,
    val confidence: Double?,
    val escalated: Boolean,
    val at: String,
    val videoOffsetSeconds: Double?,
    val durationMillis: Long,
)
