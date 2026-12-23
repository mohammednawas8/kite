package dev.kite.runner

import dev.kite.driver.AppBuild
import dev.kite.driver.DeviceSpec
import dev.kite.driver.Driver
import dev.kite.driver.Platform
import dev.kite.driver.Session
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
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

class SuiteRunnerTest {
    @get:Rule val tmp = TemporaryFolder()

    /** A fake device per session that counts how many sessions are open at once. [failOnStart] makes that call blow up. */
    private class CountingDriver(private val failOnStart: Int = 0) : Driver {
        private val fake = FakeDriver()
        override val name = fake.name
        override val capabilities = fake.capabilities
        val starts = AtomicInteger()
        val active = AtomicInteger()
        val peak = AtomicInteger()
        val closed = AtomicInteger()
        val threads: MutableSet<String> = ConcurrentHashMap.newKeySet()

        override fun start(device: DeviceSpec, app: AppBuild): Session {
            if (starts.incrementAndGet() == failOnStart) throw IllegalStateException("boom")
            if (device.serial == "dead") throw dev.kite.driver.DriverException("emulator went away")
            threads += Thread.currentThread().name
            peak.accumulateAndGet(active.incrementAndGet(), ::maxOf)
            Thread.sleep(200)
            val session = FakeDriver().start(device, app)
            return object : Session by session {
                override fun close() { active.decrementAndGet(); closed.incrementAndGet(); session.close() }
            }
        }
    }

    private val replaceCalls = AtomicInteger()

    /** One worker per serial. A serial named "dead" is a device that fails every session. [replacement] is the serial a crashed device is swapped for. */
    private fun suite(driver: CountingDriver, serials: List<String>, replacement: String? = null, retries: Int = 0): SuiteRunner {
        val base = tmp.root.toPath()
        val thresholds = Thresholds(0.95, 0.2)
        val hooks = mapOf("phone" to """echo '{"phone_number": "+971500000001"}'""")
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
        fun runner(serial: String) = TestRunner(config, driver, models, HookRunner(hooks, base), Planner(PlanStore(base), h), reporter, Progress {}, deviceSerial = serial)
        val replace = replacement?.let { r -> { _: TestRunner -> replaceCalls.incrementAndGet(); runner(r) } }
        return SuiteRunner(serials.map(::runner), reporter, config.outputDir, Progress {}, retries = retries, replaceDevice = replace)
    }

    private fun suite(workers: Int, driver: CountingDriver) = suite(driver, List(workers) { "device-$it" })

    private fun specs(vararg keys: String) = keys.map {
        SpecLoader.parse(
            "key: $it\nname: Test $it\nlabels: [android]\nsetup_hooks: [phone]\ninstructions: |-\n" +
                "  Enter {{phone_number}} and tap Continue.\n  Tap Cash out.\n  Enter \"200\" and tap Cash out now.\n  Check that the screen shows AED 200.\n",
        )
    }

    @Test
    fun `three tests on two workers each run once`() {
        val driver = CountingDriver()
        val result = suite(2, driver).run(specs("a", "b", "c"), Platform.ANDROID)
        assertEquals("results keep the original order", listOf("a", "b", "c"), result.results.map { it.key })
        assertEquals(listOf("PASSED", "PASSED", "PASSED"), result.results.map { it.verdict.name })
        assertEquals("none twice, none skipped", 3, driver.starts.get())
        assertEquals("really parallel, never more than 2", 2, driver.peak.get())
        assertEquals("both workers used", 2, driver.threads.size)
    }

    @Test
    fun `one worker runs tests one after another`() {
        val driver = CountingDriver()
        suite(1, driver).run(specs("a", "b"), Platform.ANDROID)
        assertEquals(1, driver.peak.get())
    }

    @Test
    fun `an unexpected error in one worker does not lose the other tests`() {
        val driver = CountingDriver(failOnStart = 2)
        assertThrows(IllegalStateException::class.java) { suite(2, driver).run(specs("a", "b", "c"), Platform.ANDROID) }
        assertEquals("the two other tests still ran to the end", 2, driver.closed.get())
    }

    @Test
    fun `a dead device hands its test to another device and stops taking tests`() {
        val driver = CountingDriver()
        val result = suite(driver, listOf("dead", "ok")).run(specs("a", "b", "c", "d"), Platform.ANDROID)
        assertEquals(listOf("PASSED", "PASSED", "PASSED", "PASSED"), result.results.map { it.verdict.name })
        assertEquals("the dead device tried one test only", 5, driver.starts.get())
    }

    @Test
    fun `the last device keeps going and reports device errors`() {
        val result = suite(CountingDriver(), listOf("dead")).run(specs("a", "b"), Platform.ANDROID)
        assertEquals(listOf("INFRA_ERROR", "INFRA_ERROR"), result.results.map { it.verdict.name })
    }

    @Test
    fun `a crashed device is replaced and its worker carries on`() {
        val result = suite(CountingDriver(), listOf("dead"), replacement = "new").run(specs("a", "b"), Platform.ANDROID)
        assertEquals(listOf("PASSED", "PASSED"), result.results.map { it.verdict.name })
        assertEquals(listOf("new", "new"), result.results.map { it.device })
        assertEquals(1, replaceCalls.get())
    }

    @Test
    fun `devices are not replaced forever`() {
        val result = suite(CountingDriver(), listOf("dead"), replacement = "dead").run(specs("a", "b"), Platform.ANDROID)
        assertEquals(listOf("INFRA_ERROR", "INFRA_ERROR"), result.results.map { it.verdict.name })
        assertEquals("one replacement per starting device", 1, replaceCalls.get())
    }

    @Test
    fun `a test is not retried on a device that just failed when another device can take it`() {
        val driver = CountingDriver()
        val result = suite(driver, listOf("dead", "ok"), retries = 1).run(specs("a", "b", "c", "d"), Platform.ANDROID)
        assertEquals(listOf("PASSED", "PASSED", "PASSED", "PASSED"), result.results.map { it.verdict.name })
        assertEquals("one start on the dead device, four on the good one", 5, driver.starts.get())
    }

    @Test
    fun `on a queue shared with other machines, a runner whose only device fails gives the test back and stops`() {
        val driver = CountingDriver()
        val all = specs("a", "b")
        val queue = object : TestQueue by LocalQueue(all) { override val shared = true }
        val result = suite(driver, listOf("dead")).run(all, Platform.ANDROID, queue = queue)
        assertEquals("it stops after one test instead of failing them all", 1, driver.starts.get())
        assertEquals("nothing is reported as this runner's result", emptyList<String>(), result.results.map { it.key })
        assertEquals("both tests are still there for other runners", setOf("a", "b"), setOf(queue.next()?.key, queue.next()?.key))
    }
}
