package models

import (
	"errors"
	"fmt"

	"github.com/mohammednawas8/kite/internal/spec"
)

// Router is the single entry point for step decisions and scores. The primary model handles every step; the fallback
// is only asked when the primary is unsure, out of its depth, or unavailable.
type Router struct {
	Decider Decider
	Scorer  Scorer
	// Fallbacks are optional.
	FallbackDecider Decider
	FallbackScorer  Scorer
	Thresholds      spec.Thresholds
}

// escalateBelow: decisions less confident than this are re-asked to the fallback.
const escalateBelow = 0.5

// Routed says whether the fallback answered, and if so what the primary said or why it failed.
type Routed[T any] struct {
	Value       T
	Escalated   bool
	PrimaryNote string
}

func (r *Router) Decide(req DecisionRequest, budget *Budget) (Routed[Decision], error) {
	first, err := paid(r.Decider, budget, "decide", func() (Decision, error) { return r.Decider.Decide(req) })
	var broke *BudgetError
	sure := err == nil && (first.Done || first.Confidence >= escalateBelow)
	if sure || errors.As(err, &broke) || r.FallbackDecider == nil {
		return Routed[Decision]{Value: first}, err
	}
	second, err := paid(r.FallbackDecider, budget, "decide (escalated)", func() (Decision, error) { return r.FallbackDecider.Decide(req) })
	return Routed[Decision]{Value: second, Escalated: true}, err
}

func (r *Router) Score(req ScoreRequest, budget *Budget) (Routed[Score], error) {
	first, err := paid(r.Scorer, budget, "score", func() (Score, error) { return r.Scorer.Score(req) })
	var broke *BudgetError
	if errors.As(err, &broke) {
		return Routed[Score]{}, err
	}
	if err == nil && (first.Probability <= r.Thresholds.Fail || first.Probability >= r.Thresholds.Pass) {
		return Routed[Score]{Value: r.describeMinorIssues(first, req, budget)}, nil
	}
	if r.FallbackScorer == nil {
		return Routed[Score]{Value: first}, err
	}
	note := fmt.Sprintf("%s scored %.2f, between the thresholds", first.Model, first.Probability)
	if err != nil {
		note = fmt.Sprintf("%s failed: %v", r.Scorer.ID(), err)
	}
	second, err := paid(r.FallbackScorer, budget, "score (escalated)", func() (Score, error) { return r.FallbackScorer.Score(req) })
	return Routed[Score]{second, true, note}, err
}

// describeMinorIssues: a typed scorer can tell that a passing step has a minor issue but not say what it is. Ask the
// fallback for the wording only: the verdict stays the primary's. If it can't answer, the generic note is kept.
func (r *Router) describeMinorIssues(score Score, req ScoreRequest, budget *Budget) Score {
	if r.FallbackScorer == nil || len(score.MinorIssues) == 0 || score.Probability < r.Thresholds.Pass {
		return score
	}
	described, err := paid(r.FallbackScorer, budget, "describe minor issue", func() (Score, error) { return r.FallbackScorer.Score(req) })
	if err == nil && len(described.MinorIssues) > 0 {
		score.MinorIssues = described.MinorIssues
	}
	return score
}

// ScoreIfCheap is the primary scorer's own answer with no escalation, or nil when that scorer costs money or fails.
// For asking "is the outcome already on screen?" before spending an LLM call on choosing an action.
func (r *Router) ScoreIfCheap(req ScoreRequest) *Score {
	if r.Scorer.Costly() {
		return nil
	}
	score, err := r.Scorer.Score(req)
	if err != nil {
		return nil
	}
	return &score
}

func paid[T any](model interface{ Costly() bool }, budget *Budget, what string, ask func() (T, error)) (T, error) {
	if model.Costly() {
		if err := budget.consume(what); err != nil {
			var none T
			return none, err
		}
	}
	return ask()
}
