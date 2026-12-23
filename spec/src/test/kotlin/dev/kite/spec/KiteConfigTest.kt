package dev.kite.spec

import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class KiteConfigTest {
    @get:Rule val tmp = TemporaryFolder()

    private fun load(extra: String): KiteConfig {
        val file = tmp.newFile("kite.yaml").also { it.writeText("app:\n  id: com.example.demo\n$extra") }
        return KiteConfig.load(file.toPath())
    }

    @Test fun `parallel defaults to one device`() = assertEquals(1, load("").parallel)

    @Test fun `parallel is read from the config`() = assertEquals(3, load("parallel: 3\n").parallel)

    @Test fun `parallel has no upper limit`() = assertEquals(50, load("parallel: 50\n").parallel)

    @Test
    fun `parallel below 1 or not a number is a config error`() {
        for (bad in listOf("0", "-1", "two")) {
            tmp.root.resolve("kite.yaml").delete()
            val e = assertThrows(SpecException::class.java) { load("parallel: $bad\n") }
            assertTrue(e.message, e.message!!.contains("parallel must be a whole number of at least 1"))
        }
    }
}
