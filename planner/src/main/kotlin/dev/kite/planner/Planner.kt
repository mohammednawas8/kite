package dev.kite.planner

import dev.kite.models.PlannerModel
import dev.kite.spec.Plan
import dev.kite.spec.PlanStore
import dev.kite.spec.SpecException
import dev.kite.spec.TestSpec
import dev.kite.spec.Variables

/**
 * Turns a test's instructions into steps. Plans are saved as `<key>.plan.yaml` and reused,
 * so the model only runs when a test is new or its instructions changed.
 */
class Planner(private val storeFor: (TestSpec) -> PlanStore, private val model: PlannerModel) {

    /** Saves every plan in one folder. */
    constructor(store: PlanStore, model: PlannerModel) : this({ _ -> store }, model)

    data class Result(val plan: Plan, val fresh: Boolean, val reason: String)

    fun planFor(spec: TestSpec, appVersion: String?, knownVariables: Set<String>, force: Boolean = false): Result {
        val store = storeFor(spec)
        val hash = PlanStore.hash(spec.instructions)
        val cached = store.read(spec.key)
        val reason = when {
            force -> "re-plan requested"
            cached == null -> "no saved plan"
            cached.instructionsHash != hash -> "instructions changed"
            else -> return Result(cached, fresh = false, reason = "saved plan")
        }

        val steps = model.plan(spec.name, spec.instructions, knownVariables)
        if (steps.isEmpty()) throw SpecException("Planner returned no steps for ${spec.key}")
        steps.flatMap { listOfNotNull(it.inputText, it.goal) }.flatMap(Variables::namesIn).forEach { name ->
            if (name !in knownVariables) throw SpecException("Plan for ${spec.key} uses {{$name}}, which no setup hook provides")
        }
        val plan = Plan(spec.key, hash, appVersion, model.plannerId, steps)
        store.write(plan)
        return Result(plan, fresh = true, reason = reason)
    }
}
