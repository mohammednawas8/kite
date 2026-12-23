package dev.kite.cli

import org.junit.Assert.assertEquals
import org.junit.Test

class ParallelTest {
    @Test
    fun `never more workers than tests`() {
        assertEquals(2, workerCount(requested = 5, tests = 2))
        assertEquals(1, workerCount(requested = 1, tests = 9))
    }
}
