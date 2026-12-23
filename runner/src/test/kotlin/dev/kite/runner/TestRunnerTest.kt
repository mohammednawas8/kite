package dev.kite.runner

import dev.kite.driver.Platform
import dev.kite.driver.fake.FakeDriver
import dev.kite.hooks.HookRunner
import dev.kite.models.ModelRouter
import dev.kite.models.heuristic.HeuristicModels
import dev.kite.planner.Planner
import dev.kite.reporter.Reporter
import dev.kite.spec.AppConfig
import dev.kite.spec.KiteConfig
import dev.kite.spec.Limits
import dev.kite.spec.ModelsConfig
import dev.kite.spec.PlanStore
import dev.kite.spec.SpecLoader
import dev.kite.spec.Thresholds
import dev.kite.verdict.StepVerdict
import dev.kite.verdict.TestVerdict
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.nio.file.Files
import kotlin.io.path.exists

class TestRunnerTest {
    @get:Rule val tmp = TemporaryFolder()

    private val instructions = """
        Enter {{phone_number}} and tap Continue.
        Tap Cash out.
        Enter "200" and tap Cash out now.
        Check that the screen shows AED 200.
    """.trimIndent()

    private fun runner(hooks: Map<String, String>): Pair<TestRunner, KiteConfig> {
        val base = tmp.root.toPath()
        val thresholds = Thresholds(0.95, 0.2)
        val config = KiteConfig(
            baseDir = base, platform = "android", device = null,
            app = AppConfig("com.example.demo", null, "test", reinstallEachTest = true),
            testsDir = base, outputDir = base.resolve("out"), driver = "fake", agentDeviceBinary = "agent-device",
            models = ModelsConfig("heuristic", "", "", "", "", null, "", explainFailures = true),
            thresholds = thresholds, limits = Limits(6, 40, 30), recordVideo = false, hooks = hooks,
        )
        val h = HeuristicModels()
        val models = ModelSet(h, ModelRouter(h, h, thresholds = thresholds), h)
        val reporter = Reporter(h)
        val runner = TestRunner(config, FakeDriver(), models, HookRunner(hooks, base), Planner(PlanStore(base), h), reporter, Progress {})
        return runner to config
    }

    private fun spec(checks: String = "", extra: String = "") = SpecLoader.parse(
        "key: cashout\nname: Cashout\nlabels: [android]\nsetup_hooks: [phone]\nteardown_hooks: [cleanup]\n$extra" +
            "instructions: |-\n" + instructions.prependIndent("  ") + "\n" + checks,
    )

    private val okHooks = mapOf(
        "phone" to """echo '{"phone_number": "+971500000001"}'""",
        "cleanup" to "touch cleaned-up",
        "balance" to """echo '{"available": 300}'""",
    )

    @Test
    fun `a passing flow with passing checks passes and writes reports`() {
        val (runner, config) = runner(okHooks)
        val run = runner.run(spec("checks:\n  - hook: balance\n    expect: { available: 300 }\n"), Platform.ANDROID, config.outputDir)

        assertEquals(run.reasons.toString(), TestVerdict.PASSED, run.verdict)
        assertEquals(4, run.steps.size)
        assertTrue(run.steps.all { it.verdict == StepVerdict.PASSED })
        assertTrue("{{phone_number}} was filled in", run.steps[0].goal.contains("+971500000001"))
        assertTrue(Files.exists(config.outputDir.resolve("cashout-android/report.html")))
        assertTrue(Files.exists(config.outputDir.resolve("cashout-android/actions.jsonl")))
        assertTrue("plan saved next to the test", tmp.root.toPath().resolve("cashout.plan.yaml").exists())
        assertTrue("teardown ran", tmp.root.toPath().resolve("cleaned-up").exists())
    }

    @Test
    fun `a failing backend check fails the test even though the UI passed`() {
        val (runner, config) = runner(okHooks)
        val run = runner.run(spec("checks:\n  - hook: balance\n    expect: { available: 999 }\n"), Platform.ANDROID, config.outputDir)

        assertEquals(TestVerdict.FAILED, run.verdict)
        assertTrue(run.reasons.single().contains("available: expected 999"))
        assertTrue("failed runs get an explanation", run.explanation != null)
    }

    @Test
    fun `a broken setup hook is an infra error and teardown still runs`() {
        val (runner, config) = runner(okHooks + ("phone" to "echo boom >&2; exit 3"))
        val run = runner.run(spec(), Platform.ANDROID, config.outputDir)

        assertEquals(TestVerdict.INFRA_ERROR, run.verdict)
        assertTrue(run.reasons.single().contains("exited with 3"))
        assertTrue(tmp.root.toPath().resolve("cleaned-up").exists())
    }

    @Test
    fun `a step whose outcome never appears fails and stops the test`() {
        val (runner, config) = runner(okHooks)
        val bad = SpecLoader.parse(
            "key: wrong\nname: Wrong\nlabels: [android]\nsetup_hooks: [phone]\ninstructions: |-\n  Check that the screen shows Loan approved.",
        )
        val run = runner.run(bad, Platform.ANDROID, config.outputDir)
        assertEquals(TestVerdict.FAILED, run.verdict)
        assertEquals(1, run.steps.size)
    }

    @Test
    fun `a failing test is retried the configured number of times and each attempt keeps its report`() {
        val (runner, config) = runner(okHooks)
        val bad = SpecLoader.parse(
            "key: wrong\nname: Wrong\nlabels: [android]\nsetup_hooks: [phone]\ninstructions: |-\n  Check that the screen shows Loan approved.",
        )
        val suite = SuiteRunner(listOf(runner), Reporter(null), config.outputDir, Progress {}, retries = 2).run(listOf(bad), Platform.ANDROID)
        assertEquals(listOf(1, 2, 3), suite.runs.map { it.attempt })
        assertEquals(TestVerdict.FAILED, suite.results.single().verdict)
        assertEquals(3, suite.runs.map { it.dir }.distinct().count { java.nio.file.Path.of(it).resolve("report.html").exists() })
    }

    @Test
    fun `a passing test is not retried`() {
        val (runner, config) = runner(okHooks)
        val suite = SuiteRunner(listOf(runner), Reporter(null), config.outputDir, Progress {}, retries = 2).run(listOf(spec()), Platform.ANDROID)
        assertEquals(1, suite.runs.size)
        assertEquals(TestVerdict.PASSED, suite.results.single().verdict)
    }
}
