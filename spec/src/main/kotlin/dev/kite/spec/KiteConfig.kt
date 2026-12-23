package dev.kite.spec

import java.nio.file.Path
import kotlin.io.path.exists
import kotlin.io.path.readText

/** Project settings from `kite.yaml`. Paths are resolved against the folder that holds the config file. */
data class KiteConfig(
    val baseDir: Path,
    val platform: String,
    val device: String?,
    val app: AppConfig,
    val testsDir: Path,
    val outputDir: Path,
    val driver: String,
    val agentDeviceBinary: String,
    val models: ModelsConfig,
    val thresholds: Thresholds,
    val limits: Limits,
    val recordVideo: Boolean,
    val hooks: Map<String, String>,
    /** How many more times a test that failed or hit an infra error is run again. 0 means no retry. */
    val retries: Int = 0,
    /** How many devices run tests at the same time. Above 1, Kite starts that many copies of [device]. */
    val parallel: Int = 1,
) {
    companion object {
        const val FILE_NAME = "kite.yaml"

        fun load(file: Path): KiteConfig {
            if (!file.exists()) throw SpecException("Config not found: $file (create one from kite.example.yaml)")
            val base = file.toAbsolutePath().parent
            val root = Yamls.parseMap(file.readText(), file.toString())
            val app = (root["app"] as? Map<*, *>)?.stringKeys() ?: throw SpecException("$file: 'app' with an 'id' is required")
            val models = (root["models"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
            val llm = (models["llm"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
            val jev = (models["jev"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
            val thresholds = (root["thresholds"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
            val limits = (root["limits"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
            val recording = (root["recording"] as? Map<*, *>)?.stringKeys() ?: emptyMap()
            val agentDevice = (root["agent_device"] as? Map<*, *>)?.stringKeys() ?: emptyMap()

            val platform = (root.string("platform") ?: "android").lowercase()
            if (platform !in TestSpec.KNOWN_PLATFORMS) throw SpecException("$file: platform must be android or ios")

            return KiteConfig(
                baseDir = base,
                platform = platform,
                device = root.string("device"),
                app = AppConfig(
                    id = app.string("id") ?: throw SpecException("$file: app.id is required"),
                    path = app.string("path")?.let { base.resolve(it).normalize() },
                    version = app.string("version"),
                    reinstallEachTest = app["reinstall_each_test"] as? Boolean ?: true,
                ),
                testsDir = base.resolve(root.string("tests_dir") ?: "e2e/tests").normalize(),
                outputDir = base.resolve(root.string("output_dir") ?: "kite-results").normalize(),
                driver = root.string("driver") ?: "agent-device",
                agentDeviceBinary = agentDevice.string("binary") ?: "agent-device",
                models = ModelsConfig(
                    decision = models.string("decision") ?: "jev",
                    llmModel = llm.string("model") ?: "claude-haiku-5-5",
                    // A Gemini setup shouldn't also need an Anthropic key, so its planner defaults to the same model.
                    llmPlannerModel = llm.string("planner_model")
                        ?: llm.string("model")?.takeIf { it.startsWith("gemini") } ?: "claude-sonnet-5-5",
                    llmApiKeyEnv = llm.string("api_key_env"),
                    llmBaseUrl = llm.string("base_url"),
                    jevEndpoint = jev.string("endpoint"),
                    jevApiKeyEnv = jev.string("api_key_env") ?: "JEV_API_KEY",
                    jevModel = jev.string("model") ?: "jev-latest",
                    explainFailures = models["explain_failures"] as? Boolean ?: true,
                ),
                thresholds = Thresholds(
                    pass = (thresholds["pass"] as? Number)?.toDouble() ?: 0.95,
                    fail = (thresholds["fail"] as? Number)?.toDouble() ?: 0.2,
                ).also { it.validate(file) },
                limits = Limits(
                    maxActionsPerStep = (limits["max_actions_per_step"] as? Number)?.toInt() ?: 6,
                    maxStepsPerTest = (limits["max_steps_per_test"] as? Number)?.toInt() ?: 40,
                    maxLlmCallsPerTest = (limits["max_llm_calls_per_test"] as? Number)?.toInt() ?: 30,
                ),
                recordVideo = recording["video"] as? Boolean ?: true,
                hooks = ((root["hooks"] as? Map<*, *>)?.stringKeys() ?: emptyMap()).mapValues { it.value.toString() },
                retries = when (val r = root["retries"]) {
                    null -> 0
                    is Int -> r.takeIf { it in 0..10 } ?: throw SpecException("$file: retries must be between 0 and 10, not $r")
                    else -> throw SpecException("$file: retries must be a whole number, not '$r'")
                },
                parallel = when (val p = root["parallel"]) {
                    null -> 1
                    is Int -> p.takeIf { it >= 1 }
                    else -> null
                } ?: throw SpecException("$file: parallel must be a whole number of at least 1, not '${root["parallel"]}'"),
            )
        }
    }
}

data class AppConfig(
    /** Android package name or iOS bundle id. */
    val id: String,
    /** APK or simulator .app to install. When null, the app must already be installed. */
    val path: Path?,
    /** Build identifier recorded with results and plans (e.g. a commit hash). */
    val version: String?,
    /** Reinstall before every test so each test starts from a clean app. */
    val reinstallEachTest: Boolean,
)

data class ModelsConfig(
    /** "jev" (LLM acts, Jev scores), "llm" (LLM does both) or "heuristic" (offline, for dry runs). */
    val decision: String,
    val llmModel: String,
    val llmPlannerModel: String,
    /** Null means the provider's default: ANTHROPIC_API_KEY, or GEMINI_API_KEY for `gemini-*` models. */
    val llmApiKeyEnv: String?,
    val llmBaseUrl: String?,
    val jevEndpoint: String?,
    val jevApiKeyEnv: String,
    val jevModel: String = "jev-latest",
    val explainFailures: Boolean,
)

/** Step score thresholds: at or above [pass] passes, at or below [fail] fails, anything between escalates. */
data class Thresholds(val pass: Double, val fail: Double) {
    fun validate(where: Path) {
        if (!(fail in 0.0..1.0 && pass in 0.0..1.0 && fail < pass)) {
            throw SpecException("$where: thresholds need 0 <= fail < pass <= 1")
        }
    }
}

data class Limits(
    val maxActionsPerStep: Int,
    val maxStepsPerTest: Int,
    /** Spending guard: an agent stuck in a loop can't run up a bill. */
    val maxLlmCallsPerTest: Int,
)
