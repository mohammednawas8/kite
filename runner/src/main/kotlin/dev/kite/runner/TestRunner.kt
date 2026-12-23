package dev.kite.runner

import dev.kite.driver.AppBuild
import dev.kite.driver.DeviceSpec
import dev.kite.driver.Driver
import dev.kite.driver.DriverException
import dev.kite.driver.Platform
import dev.kite.driver.Session
import dev.kite.executor.ExecutionResult
import dev.kite.executor.Executor
import dev.kite.hooks.HookException
import dev.kite.hooks.HookOutcome
import dev.kite.hooks.HookRunner
import dev.kite.models.BudgetExceededException
import dev.kite.models.CallBudget
import dev.kite.models.llm.LlmException
import dev.kite.planner.Planner
import dev.kite.recorder.RunRecorder
import dev.kite.reporter.Reporter
import dev.kite.reporter.TestRun
import dev.kite.spec.CheckResult
import dev.kite.spec.KiteConfig
import dev.kite.spec.SpecException
import dev.kite.spec.TestSpec
import dev.kite.spec.Variables
import dev.kite.verdict.VerdictEngine
import java.nio.file.Path
import java.time.Instant

/** Something to tell the person running Kite, as it happens. */
fun interface Progress {
    fun log(message: String)
}

/**
 * Runs one test from start to finish: setup hooks, plan, device session, steps, checks, verdict,
 * teardown, report. Teardown and session cleanup always run, even after a crash.
 */
class TestRunner(
    private val config: KiteConfig,
    private val driver: Driver,
    private val models: ModelSet,
    private val hooks: HookRunner,
    private val planner: Planner,
    private val reporter: Reporter,
    private val progress: Progress = Progress { println(it) },
    private val clock: () -> Instant = Instant::now,
    /** In a parallel run, the id of the emulator this runner owns (e.g. emulator-5556). */
    val deviceSerial: String? = null,
) {
    private val verdicts = VerdictEngine(config.thresholds)
    private val executor = Executor(models.router, verdicts, config.limits, clock)

    fun run(spec: TestSpec, platform: Platform, runDir: Path, replan: Boolean = false, attempt: Int = 1): TestRun {
        val started = clock()
        // Each retry keeps its own evidence next to the first attempt's.
        val testDir = runDir.resolve("${spec.key}-${platform.name.lowercase()}" + if (attempt > 1) "-attempt$attempt" else "")
        val recorder = RunRecorder(testDir, clock)
        val variables = Variables()
        val budget = CallBudget(config.limits.maxLlmCallsPerTest)

        val setup = mutableListOf<HookOutcome>()
        var teardown = emptyList<HookOutcome>()
        var checks = emptyList<CheckResult>()
        var execution: ExecutionResult? = null
        var planLabel = "not planned"
        var infraError: String? = null
        var stopReason: String? = null
        var session: Session? = null

        progress.log("> ${spec.key} (${platform.name.lowercase()})" + if (attempt > 1) " attempt $attempt" else "")
        try {
            recorder.log("test ${spec.key} on ${platform.name.lowercase()} started" + if (attempt > 1) " (attempt $attempt)" else "")
            try {
                hooks.runSetup(spec.setupHooks, variables, setup)
            } finally {
                // Names only: a hook's values can be secrets.
                setup.forEach { recorder.log("setup hook ${it.hook}: ${if (it.ok) "ok, ${it.message}" else "FAILED, ${it.message}"} (${it.durationMillis} ms)") }
            }

            val known = Variables.namesIn(spec.instructions) + variables.asMap().keys
            val planned = planner.planFor(spec, config.app.version, known, force = replan)
            planLabel = "${planned.reason} (${planned.plan.createdBy}, ${planned.plan.steps.size} steps)"
            progress.log("  plan: $planLabel")
            recorder.log("plan: $planLabel")

            val build = AppBuild(config.app.id, config.app.path)
            session = driver.start(DeviceSpec(platform, config.device, deviceSerial), build)
            val device = session
            if (config.app.reinstallEachTest) recorder.timed<Unit>("reinstall app ${build.appId}") { device.installApp(build) }
            recorder.timed<Unit>("launch app") { device.launchApp() }
            runCatching { device.startLogs() } // Device logs are evidence; a test never fails for lack of them.
            recorder.timed<Unit>("start recording") { recorder.startVideo(device, config.recordVideo && driver.capabilities.videoRecording) }

            val deadline = started.plusMillis(spec.timeoutMillis)
            execution = executor.execute(spec.name, planned.plan, session, variables, recorder, budget, deadline)
            execution.steps.forEach { s -> progress.log("  ${s.index}. ${s.goal} -> ${s.verdict.name.lowercase()}${s.probability?.let { " (%.2f)".format(it) }.orEmpty()}${if (s.warnings.isNotEmpty()) " with ${s.warnings.size} minor issue(s)" else ""}") }
            stopReason = execution.stopReason

            // Backend checks only make sense once the UI flow completed.
            if (stopReason == null) checks = hooks.runChecks(spec.checks, variables)
        } catch (e: BudgetExceededException) {
            stopReason = e.message
        } catch (e: DriverException) {
            infraError = "Device: ${e.message}"
        } catch (e: HookException) {
            infraError = "Hook: ${e.message}"
        } catch (e: LlmException) {
            infraError = "Model: ${e.message}"
        } catch (e: SpecException) {
            infraError = "Config: ${e.message}"
        } catch (e: UnsupportedOperationException) {
            infraError = e.message
        } finally {
            infraError?.let { recorder.log("infra error: $it") }
            stopReason?.let { recorder.log("stopped: $it") }
            recorder.timed<Unit>("stop recording") { recorder.stopVideo() }
            runCatching { session?.stopLogs()?.let { java.nio.file.Files.copy(it, testDir.resolve("device.log"), java.nio.file.StandardCopyOption.REPLACE_EXISTING) } }
            runCatching { session?.close() }
            teardown = hooks.runTeardown(spec.teardownHooks, variables)
            teardown.forEach { recorder.log("teardown hook ${it.hook}: ${if (it.ok) "ok" else "FAILED, ${it.message}"} (${it.durationMillis} ms)") }
            checks.forEach { recorder.log("backend check ${it.hook}: ${if (it.passed) "passed" else "FAILED, ${it.mismatches.joinToString("; ")}"}") }
        }

        val final = verdicts.judgeTest(
            steps = execution?.steps.orEmpty().map { dev.kite.verdict.StepOutcome(it.index, it.verdict, it.probability, it.note) },
            checks = checks,
            infraError = infraError,
            stopReason = stopReason?.takeIf { execution?.steps.isNullOrEmpty() || !it.startsWith("Stopped after step") },
        )
        recorder.log("verdict: ${final.verdict}${final.reasons.joinToString("") { "; $it" }} after ${(clock().toEpochMilli() - started.toEpochMilli()) / 1000} s, ${budget.used} paid model calls")
        var run = TestRun(
            key = spec.key,
            name = spec.name,
            instructions = spec.instructions,
            platform = platform.name.lowercase(),
            appVersion = config.app.version,
            verdict = final.verdict,
            reasons = final.reasons,
            steps = execution?.steps.orEmpty(),
            checks = checks,
            hooks = setup.map { it.toReport("setup") } + teardown.map { it.toReport("teardown") },
            plan = planLabel,
            startedAt = started.toString(),
            durationMillis = clock().toEpochMilli() - started.toEpochMilli(),
            modelCalls = budget.used,
            videoFiles = recorder.videoFiles.map { it.toString() },
            explanation = null,
            dir = testDir.toString(),
            attempt = attempt,
            device = deviceSerial ?: config.device,
        )
        run = reporter.explain(run, execution?.lastScreen)
        reporter.write(run)
        progress.log("  ${run.verdict} in ${run.durationMillis / 1000}s -> ${testDir.resolve("report.html")}")
        run.reasons.forEach { progress.log("    - $it") }
        return run
    }
}

/** Secrets a hook prints (tokens, keys, passwords) are cut short so they never land in a report file. */
private val SECRET_NAME = Regex("token|secret|password|passcode|key", RegexOption.IGNORE_CASE)

private fun HookOutcome.toReport(phase: String) = dev.kite.reporter.HookReport(
    phase = phase,
    name = hook,
    ok = ok,
    message = message,
    output = output.mapValues { (k, v) -> if (SECRET_NAME.containsMatchIn(k)) v.take(6) + "… (hidden)" else v },
    durationMillis = durationMillis,
)
