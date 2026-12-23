package dev.kite.spec

import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class SpecLoaderTest {

    @Test
    fun `parses the Autosana-compatible format with Kite's optional fields`() {
        val spec = SpecLoader.parse(
            """
            key: business-cashout-android
            name: Business Cashout
            labels: [android, android-regression]
            priority: high
            timeout: 90s
            setup_hooks:
              - generate-phone-number
              - topup-balance:
                  amount: 500
            instructions: |-
              Log in with {{phone_number}}.
            checks:
              - hook: get-balance
                expect: { available: 300 }
            """.trimIndent(),
        )
        assertEquals("business-cashout-android", spec.key)
        assertEquals(setOf("android"), spec.platforms)
        assertEquals(Priority.HIGH, spec.priority)
        assertEquals(90_000L, spec.timeoutMillis)
        assertEquals(listOf(HookCall("generate-phone-number"), HookCall("topup-balance", mapOf("amount" to 500))), spec.setupHooks)
        assertEquals(mapOf("available" to 300), spec.checks.single().expect)
    }

    @Test
    fun `Autosana files without Kite fields get defaults`() {
        val spec = SpecLoader.parse("key: k\nname: N\nlabels: [android]\nsetup_hooks: [create-user]\ninstructions: |-\n  Tap Send.")
        assertEquals(Priority.NORMAL, spec.priority)
        assertEquals(SpecLoader.DEFAULT_TIMEOUT_MILLIS, spec.timeoutMillis)
        assertTrue(spec.checks.isEmpty())
    }

    @Test
    fun `missing instructions is a clear error`() {
        val e = assertThrows(SpecException::class.java) { SpecLoader.parse("key: k\nname: N") }
        assertTrue(e.message!!.contains("instructions"))
    }

    @Test
    fun `variables are filled in and unknown ones fail loudly`() {
        val vars = Variables(mapOf("phone_number" to "+971500000001"))
        assertEquals("Log in with +971500000001", vars.interpolate("Log in with {{phone_number}}"))
        assertThrows(SpecException::class.java) { vars.interpolate("{{phone_numbr}}") }
    }

    @Test
    fun `durations accept common units`() {
        assertEquals(300L, Durations.parseMillis("300ms"))
        assertEquals(5 * 60_000L, Durations.parseMillis("5m"))
        assertEquals(30_000L, Durations.parseMillis("30"))
    }
}
