package dev.kite.runner

import dev.kite.models.Explainer
import dev.kite.models.ModelRouter
import dev.kite.models.PlannerModel
import dev.kite.models.heuristic.HeuristicModels
import dev.kite.models.jev.JevHttpClient
import dev.kite.models.jev.JevModels
import dev.kite.models.llm.llmClientFromEnv
import dev.kite.models.llm.LlmModels
import dev.kite.spec.KiteConfig
import dev.kite.spec.SpecException

/** The models one Kite run uses, built from `models:` in kite.yaml. */
class ModelSet(val planner: PlannerModel, val router: ModelRouter, val explainer: Explainer?)

object ModelFactory {

    fun create(config: KiteConfig, decisionOverride: String? = null): ModelSet {
        val m = config.models
        fun llm(): LlmModels = LlmModels(
            client = llmClientFromEnv(m.llmModel, m.llmApiKeyEnv, m.llmBaseUrl),
            plannerClient = llmClientFromEnv(m.llmPlannerModel, m.llmApiKeyEnv, m.llmBaseUrl),
        )

        return when (val decision = decisionOverride ?: m.decision) {
            "heuristic" -> {
                val h = HeuristicModels()
                ModelSet(h, ModelRouter(h, h, thresholds = config.thresholds), h)
            }
            "llm" -> {
                val l = llm()
                ModelSet(l, ModelRouter(l, l, thresholds = config.thresholds), l.takeIf { m.explainFailures })
            }
            "jev" -> {
                // The cheap LLM picks every action and Jev scores every step. The LLM also plans, explains
                // failures, and scores when Jev is unsure or unavailable.
                val l = llm()
                val jev = JevModels(JevHttpClient(m.jevEndpoint, System.getenv(m.jevApiKeyEnv), m.jevModel))
                ModelSet(
                    planner = l,
                    router = ModelRouter(l, jev, fallbackScorer = l, thresholds = config.thresholds),
                    explainer = l.takeIf { m.explainFailures },
                )
            }
            else -> throw SpecException("models.decision must be llm, jev or heuristic, not '$decision'")
        }
    }
}
