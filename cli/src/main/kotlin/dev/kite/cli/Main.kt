package dev.kite.cli

import dev.kite.driver.Driver
import dev.kite.driver.DriverException
import dev.kite.driver.Platform
import dev.kite.driver.agentdevice.AgentDeviceDriver
import dev.kite.driver.fake.FakeDriver
import dev.kite.hooks.HookRunner
import dev.kite.planner.Planner
import dev.kite.reporter.Reporter
import dev.kite.runner.AndroidEmulators
import dev.kite.runner.GitRefQueue
import dev.kite.runner.ModelFactory
import dev.kite.runner.Progress
import dev.kite.runner.SuiteRunner
import dev.kite.runner.TestRunner
import dev.kite.spec.KiteConfig
import dev.kite.spec.PlanStore
import dev.kite.spec.SpecException
import dev.kite.spec.SpecLoader
import dev.kite.spec.TestSpec
import dev.kite.spec.Variables
import dev.kite.verdict.TestVerdict
import java.nio.file.Path
import kotlin.system.exitProcess

const val VERSION = "0.1.0"

private val HELP = """
    kite $VERSION: AI-driven E2E tests for Android and iOS (local runs)

    Usage:
      kite run [test-key ...] [options]   Run tests (all tests for the platform when no key or label is given)
      kite plan <test-key> [--force]      Create or refresh a test's saved plan without running it
      kite list [--label <label>]         List tests
      kite report merge --out <dir> <results-dir> ...
                                          Join the results of several machines into one report and one exit code
      kite --version

    Options:
      --config <path>       Config file (default: ./kite.yaml)
      --label <label>       Only tests with this label (e.g. smoke, android-regression)
      --platform <p>        android or ios (default: platform in kite.yaml)
      --device <name>       Emulator/simulator name (default: device in kite.yaml)
      --serial <id>         Use this running device (e.g. emulator-5554), whatever its name; for CI, where something
                            else has already started the emulator
      --driver <name>       agent-device (default) or fake (built-in demo app, no device needed)
      --models <name>       llm, jev or heuristic (overrides models.decision)
      --parallel <n>        Run on n Android emulators at once; Kite starts n copies of the device and stops them after.
                            With --serial, that device is one of the n and Kite starts n-1 copies
      --queue github        In GitHub Actions: share the tests with the other runners of the same workflow run,
                            each test going to whichever runner is free first (needs GITHUB_TOKEN with contents: write)
      --replan              Ignore saved plans and plan again

    Exit codes: 0 all passed · 1 a test failed · 2 infrastructure or usage error
""".trimIndent()

fun main(args: Array<String>) {
    exitProcess(
        try {
            Cli(args.toList()).run()
        } catch (e: SpecException) {
            System.err.println("kite: ${e.message}"); 2
        } catch (e: UsageException) {
            System.err.println("kite: ${e.message}\n\n$HELP"); 2
        } catch (e: Exception) {
            // Kite itself broke: exit 2, never 1, so CI does not read a crash as a failed test.
            e.printStackTrace(); 2
        },
    )
}

/** Never more workers than tests: an idle emulator costs boot time and memory for nothing. */
internal fun workerCount(requested: Int, tests: Int): Int = minOf(requested, tests)

class UsageException(message: String) : Exception(message)

class Cli(args: List<String>) {
    private val command = args.firstOrNull()
    private val positional = mutableListOf<String>()
    private val options = mutableMapOf<String, String>()
    private val flags = mutableSetOf<String>()

    init {
        val rest = args.drop(1).iterator()
        while (rest.hasNext()) {
            val arg = rest.next()
            when {
                arg in setOf("--replan", "--force", "--help", "-h") -> flags += arg
                arg.startsWith("--") -> options[arg] = if (rest.hasNext()) rest.next() else throw UsageException("$arg needs a value")
                else -> positional += arg
            }
        }
    }

    fun run(): Int = when (command) {
        null, "help", "--help", "-h" -> { println(HELP); 0 }
        "--version", "version" -> { println("kite $VERSION"); 0 }
        "list" -> list()
        "plan" -> plan()
        "run" -> runTests()
        "report" -> mergeReports()
        else -> throw UsageException("Unknown command '$command'")
    }

    private val config: KiteConfig by lazy { KiteConfig.load(Path.of(options["--config"] ?: KiteConfig.FILE_NAME)) }

    private fun selectTests(): List<TestSpec> {
        val all = SpecLoader.loadAll(config.testsDir)
        val label = options["--label"]
        val selected = all
            .filter { positional.isEmpty() || it.key in positional }
            .filter { label == null || it.hasLabel(label) }
        val unknown = positional - all.map { it.key }.toSet()
        if (unknown.isNotEmpty()) throw UsageException("No test with key ${unknown.joinToString()} in ${config.testsDir}")
        return selected
    }

    /** Plans live next to their test files, so they're reviewed in the same PR as the test. */
    private fun planStoreFor(): (TestSpec) -> PlanStore = { spec -> PlanStore(spec.source?.parent ?: config.testsDir) }

    private fun list(): Int {
        selectTests().forEach { println("${it.key.padEnd(40)} ${it.labels.joinToString(",")}") }
        return 0
    }

    private fun plan(): Int {
        val key = positional.singleOrNull() ?: throw UsageException("kite plan needs exactly one test key")
        val spec = selectTests().single()
        val models = ModelFactory.create(config, options["--models"])
        val planner = Planner(planStoreFor(), models.planner)
        val result = planner.planFor(spec, config.app.version, Variables.namesIn(spec.instructions), force = "--force" in flags)
        println("Plan for $key (${result.reason}):")
        result.plan.steps.forEach { println("  ${it.index}. ${it.goal}\n     expect: ${it.expectedOutcome}${it.inputText?.let { t -> "\n     input: $t" }.orEmpty()}") }
        return 0
    }

    /** The tests selected by keys and label that run on [platform]. */
    private fun testsFor(platform: Platform) = selectTests().filter { it.platforms.isEmpty() || platform.name.lowercase() in it.platforms }

    private fun mergeReports(): Int {
        if (positional.firstOrNull() != "merge") throw UsageException("Use: kite report merge --out <dir> <results-dir> ...")
        val out = Path.of(options["--out"] ?: throw UsageException("kite report merge needs --out <dir>"))
        val inputs = positional.drop(1).map { Path.of(it) }.filter { java.nio.file.Files.isDirectory(it) }
        positional.clear() // The folders are not test keys; which tests were expected comes from --label alone.
        val platform = Platform.parse(options["--platform"] ?: config.platform)
        val results = dev.kite.reporter.ReportMerge.merge(inputs, out, testsFor(platform).associate { it.key to it.name }, platform.name.lowercase())
        println("${results.count { it.verdict == TestVerdict.PASSED }}/${results.size} passed, " +
            "${results.count { it.verdict == TestVerdict.FAILED }} failed, ${results.count { it.verdict == TestVerdict.INFRA_ERROR }} infra errors. Report: ${out.resolve("index.html")}")
        return exitCode(results)
    }

    private fun exitCode(results: List<dev.kite.reporter.TestRun>) = when {
        results.any { it.verdict == TestVerdict.INFRA_ERROR } -> 2
        results.any { it.verdict == TestVerdict.FAILED } -> 1
        else -> 0
    }

    private fun runTests(): Int {
        val platform = Platform.parse(options["--platform"] ?: config.platform)
        val specs = testsFor(platform)
        if (specs.isEmpty()) { println("No tests to run for ${platform.name.lowercase()}."); return 0 }

        val driverName = options["--driver"] ?: config.driver
        val driver: Driver = when (driverName) {
            "agent-device" -> AgentDeviceDriver(binary = config.agentDeviceBinary)
            "fake" -> FakeDriver()
            else -> throw UsageException("Unknown driver '$driverName' (use agent-device or fake)")
        }
        val models = ModelFactory.create(config, options["--models"])
        val reporter = Reporter(models.explainer)
        val hooks = HookRunner(config.hooks, config.baseDir)
        val runConfig = config.copy(device = options["--device"] ?: config.device)
        val planner = Planner(planStoreFor(), models.planner)
        val queue = when (val name = options["--queue"]) {
            null -> null
            "github" -> try {
                GitRefQueue.fromEnv(specs.sortedBy { it.priority.ordinal })
            } catch (e: IllegalStateException) {
                throw UsageException(e.message.orEmpty())
            }
            else -> throw UsageException("Unknown queue '$name' (use github)")
        }
        fun suite(runners: List<TestRunner>, replaceDevice: ((TestRunner) -> TestRunner?)? = null) =
            SuiteRunner(runners, reporter, config.outputDir, retries = config.retries, replaceDevice = replaceDevice)
                .run(specs, platform, replan = "--replan" in flags, queue = queue)

        val requested = options["--parallel"]?.let { it.toIntOrNull()?.takeIf { n -> n >= 1 } ?: throw UsageException("--parallel must be a whole number of at least 1, not '$it'") }
            ?: config.parallel
        val workers = workerCount(requested, specs.size)
        val suite = when {
            workers == 1 -> suite(listOf(TestRunner(runConfig, driver, models, hooks, planner, reporter, deviceSerial = options["--serial"])))
            // The fake driver has no devices to start, so a dry run can still exercise the worker pool.
            driverName == "fake" -> suite(List(workers) { i -> TestRunner(runConfig, FakeDriver(), models, hooks, planner, reporter, Progress { println("[fake-${i + 1}] $it") }) })
            platform != Platform.ANDROID -> throw UsageException("--parallel above 1 works on Android only for now")
            else -> {
                val avd = runConfig.device ?: throw UsageException("parallel needs 'device:' in kite.yaml, the emulator to copy")
                // A device already running (--serial, e.g. booted by CI) is the first worker; Kite starts the rest.
                val given = listOfNotNull(options["--serial"])
                AndroidEmulators(avd, headless = System.getenv("CI") != null, avoidSerials = driver::claimedDevices).use { emulators ->
                    println("Starting ${workers - given.size} copies of emulator $avd...")
                    val serials = try {
                        given + emulators.start(workers - given.size)
                    } catch (e: DriverException) {
                        System.err.println("kite: ${e.message}"); return 2
                    }
                    println("Ready: ${serials.joinToString()}")
                    fun runnerOn(serial: String) = TestRunner(runConfig, driver, models, hooks, planner, reporter, Progress { println("[$serial] $it") }, deviceSerial = serial)
                    // A crashed or frozen copy is swapped for a fresh one, so the run keeps its speed.
                    suite(serials.map(::runnerOn)) { broken -> broken.deviceSerial?.let(emulators::replace)?.let(::runnerOn) }
                }
            }
        }
        return exitCode(suite.results)
    }
}
