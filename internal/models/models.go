// Package models holds everything that thinks: planning, choosing actions, scoring steps and explaining failures.
package models

import (
	"fmt"
	"os"
	"strings"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/spec"
)

// Planner splits a test's instructions into steps. Called once per test, then the plan is cached.
type Planner interface {
	// PlannerID is recorded in the plan as the model that made it.
	PlannerID() string
	Plan(testName, instructions string, knownVariables []string) ([]spec.Step, error)
}

// Decider picks the next action for a step.
type Decider interface {
	// Costly is true when each call costs money (LLM); those count against the per-test call budget.
	Costly() bool
	Decide(DecisionRequest) (Decision, error)
}

// Scorer says how likely it is that a step reached its expected outcome.
type Scorer interface {
	ID() string
	Costly() bool
	Score(ScoreRequest) (Score, error)
}

// Explainer explains a failure in plain language for the report. It never changes the verdict.
type Explainer interface {
	Explain(Failure) (string, error)
}

type DecisionRequest struct {
	// Step has its variables already filled in.
	Step   spec.Step
	Screen *driver.Screen
	// History is the actions already taken in this step, oldest first.
	History []string
}

type Decision struct {
	// Action to perform, or nil when Done, or when the model gave no usable one.
	Action *driver.Action
	// Done: the model thinks the expected outcome is already on screen.
	Done bool
	// Confidence is 0..1. A low one makes the router escalate.
	Confidence float64
	Reasoning  string
	Model      string
}

type ScoreRequest struct {
	Step spec.Step
	// Before is nil when there is nothing to compare with.
	Before, After *driver.Screen
	ActionsTaken  []string
	// TestName is what the whole test is about, so a scorer can tell a detail from the point of the test.
	TestName string
	// Seen are the distinct screens between Before and After in this step, oldest first. An outcome can be spread over
	// several screens (a list that needs scrolling), and the first and last screen alone don't show all of it.
	Seen []*driver.Screen
}

// renderSeen is the text of Seen for a prompt, or "" when there is none.
func (r ScoreRequest) renderSeen() string {
	var lines []string
	for i, screen := range r.Seen {
		if text := screen.VisibleText(); len(text) > 0 {
			lines = append(lines, fmt.Sprintf("Screen %d: %s", i+1, strings.Join(text[:min(len(text), 40)], " | ")))
		}
	}
	return strings.Join(lines, "\n")
}

type Score struct {
	// Probability (0..1) that the expected outcome was reached.
	Probability float64
	Reasoning   string
	Model       string
	// MinorIssues: the step achieved its purpose, but something on screen differs from what was expected (a label,
	// copy, layout). They never fail a step; the report shows them as warnings. A major issue is the purpose not being
	// achieved, which shows as a low Probability.
	MinorIssues []string
}

type Failure struct {
	TestName, Instructions    string
	StepGoal, StepExpected    string
	StepSummaries, CheckFails []string
	LastScreen                *driver.Screen
}

// BudgetError: the test used up its paid model calls.
type BudgetError struct{ Msg string }

func (e *BudgetError) Error() string { return e.Msg }

// Budget caps paid model calls per test so a stuck agent can't run up a bill.
type Budget struct{ Max, Used int }

func (b *Budget) consume(what string) error {
	if b.Used >= b.Max {
		return &BudgetError{fmt.Sprintf("Model call budget of %d per test used up (at: %s)", b.Max, what)}
	}
	b.Used++
	return nil
}

// Set is the models one Kite run uses.
type Set struct {
	Planner Planner
	Router  *Router
	// Explainer is nil when failures are not explained.
	Explainer Explainer
}

// Create builds the models from `models:` in kite.yaml. override replaces models.decision unless it is "".
func Create(c *spec.Config, override string) (*Set, error) {
	m := c.Models
	decision := m.Decision
	if override != "" {
		decision = override
	}
	if decision == "heuristic" {
		h := Heuristic{}
		return &Set{h, &Router{Decider: h, Scorer: h, Thresholds: c.Thresholds}, h}, nil
	}
	if decision != "llm" && decision != "jev" {
		return nil, spec.Errorf("models.decision must be llm, jev or heuristic, not '%s'", decision)
	}
	client, err := clientFromEnv(m.LLM.Model, m.LLM.APIKeyEnv, m.LLM.BaseURL)
	if err != nil {
		return nil, err
	}
	planner, err := clientFromEnv(m.LLM.PlannerModel, m.LLM.APIKeyEnv, m.LLM.BaseURL)
	if err != nil {
		return nil, err
	}
	l := &LLM{Client: client, PlannerClient: planner}
	set := &Set{Planner: l, Router: &Router{Decider: l, Scorer: l, Thresholds: c.Thresholds}}
	if m.ExplainFailures {
		set.Explainer = l
	}
	if decision == "jev" {
		// The cheap LLM picks every action and Jev scores every step. The LLM also plans, explains failures, and scores
		// when Jev is unsure or unavailable.
		set.Router.Scorer = &Jev{Endpoint: m.Jev.Endpoint, APIKey: os.Getenv(m.Jev.APIKeyEnv), Model: m.Jev.Model}
		set.Router.FallbackScorer = l
	}
	return set, nil
}
