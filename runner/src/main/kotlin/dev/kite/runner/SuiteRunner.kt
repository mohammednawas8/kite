package dev.kite.runner

import dev.kite.driver.Platform
import dev.kite.reporter.Reporter
import dev.kite.reporter.TestRun
import dev.kite.spec.TestSpec
import java.nio.file.Path
import java.time.LocalDateTime
import java.time.format.DateTimeFormatter
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.atomic.AtomicInteger
import kotlin.concurrent.thread

/**
 * Runs a set of tests and writes the run summary. Each [TestRunner] owns one device and is one worker:
 * workers take tests from a shared queue until it is empty.
 */
class SuiteRunner(
    private val testRunners: List<TestRunner>,
    private val reporter: Reporter,
    private val outputDir: Path,
    private val progress: Progress = Progress { println(it) },
    /** From `retries:` in kite.yaml: extra runs for a test that did not pass. */
    private val retries: Int = 0,
    /** Given a runner whose device failed, returns a runner on a fresh device, or null when the device is fine or cannot be replaced. */
    private val replaceDevice: ((TestRunner) -> TestRunner?)? = null,
) {
    /** [runs] holds every attempt, in test order; [results] holds each test's last attempt, which is its result. */
    data class SuiteResult(val runDir: Path, val runs: List<TestRun>, val results: List<TestRun>)

    /** [queue] defaults to these tests in memory; pass a shared one when several machines split the same tests. */
    fun run(specs: List<TestSpec>, platform: Platform, replan: Boolean = false, queue: TestQueue? = null): SuiteResult {
        val runDir = outputDir.resolve(LocalDateTime.now().format(DateTimeFormatter.ofPattern("yyyyMMdd-HHmmss")))
        val ordered = specs.sortedBy { it.priority.ordinal }
        @Suppress("NAME_SHADOWING") val queue = queue ?: LocalQueue(ordered)
        val done = ConcurrentHashMap<String, List<TestRun>>()
        val crashes = ConcurrentLinkedQueue<Throwable>()
        val alive = AtomicInteger(testRunners.size)
        val replacements = AtomicInteger()

        fun work(first: TestRunner) {
            var testRunner = first
            while (true) {
                val spec = queue.next() ?: return
                val tries = mutableListOf<TestRun>()
                // Stop at the first pass; a plan is only regenerated once.
                while (tries.size <= retries && tries.lastOrNull()?.verdict?.name != "PASSED") {
                    // A retry on a device that just failed is wasted when a fresh or another device can take the test.
                    if (tries.lastOrNull()?.isDeviceError() == true && (replaceDevice != null || alive.get() > 1 || queue.shared)) break
                    if (tries.isNotEmpty()) progress.log("  retrying ${spec.key} (${tries.size} of $retries)")
                    tries += testRunner.run(spec, platform, runDir, replan && tries.isEmpty(), attempt = tries.size + 1)
                }
                if (tries.last().isDeviceError()) {
                    val device = tries.last().device ?: "this device"
                    // Capped at one replacement per starting device, so a test that kills every device cannot loop forever.
                    val fresh = replaceDevice?.takeIf { replacements.getAndIncrement() < testRunners.size }?.invoke(testRunner)
                    if (fresh != null) {
                        progress.log("  $device stopped working: replaced, ${spec.key} runs again")
                        queue.giveBack(spec)
                        testRunner = fresh
                        continue
                    }
                    // A dead device would turn every remaining test into an infra error within seconds, while the
                    // healthy devices are still busy. Give the test back and retire this worker, unless it is the last
                    // one anywhere: on a shared queue other machines can still take the test.
                    if (alive.getAndUpdate { if (it > 1) it - 1 else it } > 1 || queue.shared) {
                        progress.log("  device problem on $device: ${spec.key} goes to another device, this one takes no more tests")
                        queue.giveBack(spec)
                        return
                    }
                }
                done[spec.key] = tries
            }
        }

        if (testRunners.size == 1) {
            work(testRunners.single())
        } else {
            // A worker that crashes stops; the others still empty the queue, then the crash is reported.
            testRunners.map { runner -> thread { try { work(runner) } catch (e: Throwable) { crashes += e } } }.forEach { it.join() }
        }
        val attempts = ordered.mapNotNull { done[it.key] }
        val runs = attempts.flatten()
        val results = attempts.map { it.last() }
        reporter.writeSummary(runDir, runs)
        val flaky = attempts.count { it.size > 1 && it.last().verdict.name == "PASSED" }
        progress.log("")
        progress.log("${results.count { it.verdict.name == "PASSED" }}/${results.size} passed" +
            (if (flaky > 0) " ($flaky only after a retry)" else "") + ". Report: ${runDir.resolve("index.html")}")
        crashes.firstOrNull()?.let { throw it }
        return SuiteResult(runDir, runs, results)
    }
}

private fun TestRun.isDeviceError() = verdict.name == "INFRA_ERROR" && reasons.any { it.startsWith("Device:") }
