package models

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/jsonv"
	"github.com/mohammednawas8/kite/internal/spec"
)

var (
	//go:embed prompts/plan.txt
	planPrompt string
	//go:embed prompts/decide.txt
	decidePrompt string
	//go:embed prompts/score.txt
	scorePrompt string
	//go:embed prompts/explain.txt
	explainPrompt string
	//go:embed prompts/json_rules.txt
	jsonRules string
)

const (
	// criticalMismatchScore is low enough to fail a step under any sensible fail threshold.
	criticalMismatchScore = 0.05
	// maxMoreRefs: agent-device presses at most 16 keys in one command.
	maxMoreRefs = 15
)

// LLM plans, decides, scores and explains with a large language model. Prompts ask for strict JSON.
type LLM struct {
	Client Client
	// PlannerClient makes the plans.
	PlannerClient Client
}

func (l *LLM) ID() string        { return "llm:" + l.Client.Model() }
func (l *LLM) PlannerID() string { return "llm:" + l.PlannerClient.Model() }
func (l *LLM) Costly() bool      { return true }

func (l *LLM) Plan(testName, instructions string, knownVariables []string) ([]spec.Step, error) {
	variables := "none"
	if names := slices.Compact(slices.Sorted(slices.Values(knownVariables))); len(names) > 0 {
		variables = "{{" + strings.Join(names, "}}, {{") + "}}"
	}
	prompt := fmt.Sprintf("Test: %s\nAvailable variables: %s\n\nInstructions:\n%s", testName, variables, instructions)
	reply, err := askJSON(l.PlannerClient, planPrompt, prompt, nil, 8192) // long flows plan into 30+ steps
	if err != nil {
		return nil, err
	}
	var steps []spec.Step
	for i, s := range reply.Get("steps").Items() {
		step := spec.Step{Index: i + 1, Goal: s.Get("goal").Text(""), ExpectedOutcome: s.Get("expected_outcome").Text("")}
		if strings.TrimSpace(step.Goal) == "" {
			return nil, errorf("Planner step %d has no goal", i+1)
		}
		if strings.TrimSpace(step.ExpectedOutcome) == "" {
			return nil, errorf("Planner step %d has no expected_outcome", i+1)
		}
		if input := s.Get("input_text").Text(""); strings.TrimSpace(input) != "" {
			step.InputText = input
		}
		steps = append(steps, step)
	}
	if len(steps) == 0 {
		return nil, errorf("Planner returned no steps")
	}
	return steps, nil
}

func (l *LLM) Decide(r DecisionRequest) (Decision, error) {
	var p strings.Builder
	fmt.Fprintf(&p, "Step goal: %s\nExpected outcome: %s\n", r.Step.Goal, r.Step.ExpectedOutcome)
	if r.Step.InputText != "" {
		fmt.Fprintf(&p, "Text to enter in this step: %s\n", r.Step.InputText)
	}
	if len(r.History) > 0 {
		fmt.Fprintf(&p, "Already done in this step: %s\n", strings.Join(r.History, "; "))
	}
	fmt.Fprintf(&p, "\nScreen elements:\n%s", r.Screen.Render(driver.PromptElements))
	reply, err := askJSON(l.Client, decidePrompt, p.String(), r.Screen.Screenshot, 400)
	if err != nil {
		return Decision{}, err
	}
	return l.toDecision(reply, r), nil
}

func (l *LLM) toDecision(reply jsonv.V, r DecisionRequest) Decision {
	kind := strings.ToLower(reply.Get("action").Text(""))
	d := Decision{Done: kind == "done", Confidence: clamp(reply.Get("confidence").Float(0.5)), Reasoning: reply.Get("reasoning").Text(""), Model: l.ID()}
	onScreen := func(v jsonv.V) (string, bool) {
		ref, ok := v.Str()
		ref = "@" + strings.TrimPrefix(ref, "@")
		return ref, ok && r.Screen.Find(ref) != nil
	}
	ref, known := onScreen(reply.Get("ref"))
	switch kind {
	case "tap":
		if known {
			a := driver.Action{Kind: driver.Tap, Target: ref}
			for _, v := range reply.Get("more_refs").Items() {
				more, ok := onScreen(v)
				if !ok || len(a.More) == maxMoreRefs {
					break // A ref that isn't on screen ends the list there.
				}
				a.More = append(a.More, more)
			}
			d.Action = &a
		}
	case "type":
		if known {
			d.Action = &driver.Action{Kind: driver.TypeText, Target: ref, Text: reply.Get("text").Text(r.Step.InputText)}
		}
	case "scroll":
		direction := strings.ToLower(reply.Get("direction").Text(""))
		if !slices.Contains([]string{"up", "down", "left", "right"}, direction) {
			direction = "down"
		}
		d.Action = &driver.Action{Kind: driver.Scroll, Direction: direction}
	case "back", "enter", "hide_keyboard":
		d.Action = &driver.Action{Kind: driver.Kind(kind)}
	case "wait":
		d.Action = &driver.Action{Kind: driver.Wait, For: time.Second}
	}
	if !d.Done && d.Action == nil {
		d.Confidence = 0 // An action on a ref that isn't on screen is a hallucination: make the router escalate.
	}
	return d
}

func (l *LLM) Score(r ScoreRequest) (Score, error) {
	var p strings.Builder
	if r.TestName != "" {
		fmt.Fprintf(&p, "Test: %s\n", r.TestName)
	}
	actions := "none"
	if len(r.ActionsTaken) > 0 {
		actions = strings.Join(r.ActionsTaken, "; ")
	}
	fmt.Fprintf(&p, "Step goal: %s\nExpected outcome: %s\nActions taken: %s\n\n", r.Step.Goal, r.Step.ExpectedOutcome, actions)
	// Outcomes like "the currencies are swapped" can only be judged against where the step started.
	if r.Before != nil {
		fmt.Fprintf(&p, "Screen elements before the actions:\n%s\n\n", r.Before.Render(driver.PromptElements))
	}
	if seen := r.renderSeen(); seen != "" {
		fmt.Fprintf(&p, "Screens seen during this step, oldest first (text only):\n%s\n\n", seen)
	}
	fmt.Fprintf(&p, "Screen elements after the actions (the screenshot shows this screen):\n%s", r.After.Render(driver.PromptElements))
	reply, err := askJSON(l.Client, scorePrompt, p.String(), r.After.Screenshot, 500)
	if err != nil {
		return Score{}, err
	}
	score := Score{Probability: clamp(reply.Get("goal_achieved").Float(0)), Reasoning: reply.Get("reasoning").Text(""), Model: l.ID()}
	// Major: the goal was missed, or something critical (amount, limit, error, money, security) is wrong.
	if reply.Get("critical_mismatch").Bool(false) {
		score.Probability = min(score.Probability, criticalMismatchScore)
	}
	// Minor: the goal was reached but a named detail differs.
	for _, v := range reply.Get("detail_mismatches").Items() {
		if issue := strings.TrimSpace(v.Text("")); issue != "" {
			score.MinorIssues = append(score.MinorIssues, issue)
		}
	}
	return score, nil
}

func (l *LLM) Explain(f Failure) (string, error) {
	var p strings.Builder
	fmt.Fprintf(&p, "Test: %s\nInstructions: %s\n", f.TestName, f.Instructions)
	if f.StepGoal != "" {
		fmt.Fprintf(&p, "Failed step: %s (expected: %s)\n", f.StepGoal, f.StepExpected)
	}
	if len(f.CheckFails) > 0 {
		fmt.Fprintf(&p, "Backend check failures: %s\n", strings.Join(f.CheckFails, "; "))
	}
	p.WriteString("Steps:\n")
	for _, s := range f.StepSummaries {
		fmt.Fprintf(&p, "- %s\n", s)
	}
	var image []byte
	if f.LastScreen != nil {
		fmt.Fprintf(&p, "Last screen:\n%s\n", f.LastScreen.Render(driver.PromptElements))
		image = f.LastScreen.Screenshot
	}
	text, err := l.Client.Complete(explainPrompt, p.String(), image, 500)
	return strings.TrimSpace(text), err
}

// askJSON asks for a JSON reply under strict output rules. A reply that still is not valid JSON (cheap models slip,
// most often on a quote inside a string) is quoted back once with the parser's complaint; a second bad one is an error.
func askJSON(client Client, system, prompt string, image []byte, maxTokens int) (jsonv.V, error) {
	system += "\n\n" + jsonRules
	reply, err := client.Complete(system, prompt, image, maxTokens)
	if err != nil {
		return jsonv.V{}, err
	}
	value, err := extractJSON(reply)
	if err == nil {
		return value, nil
	}
	again := fmt.Sprintf("%s\n\nYour previous reply was not valid JSON (%v):\n%s\n\nSend the same answer again as one valid JSON object, following the output rules exactly.", prompt, err, reply)
	if reply, err = client.Complete(system, again, image, maxTokens); err != nil {
		return jsonv.V{}, err
	}
	if value, err = extractJSON(reply); err != nil {
		return value, errorf("Model reply was not valid JSON (%v): %s", err, clip(reply, 200))
	}
	return value, nil
}

// extractJSON pulls the first JSON object out of a model reply, tolerating code fences or stray text around it.
func extractJSON(reply string) (jsonv.V, error) {
	start, end := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if start < 0 || end <= start {
		return jsonv.V{}, fmt.Errorf("no JSON object found")
	}
	return jsonv.Parse(reply[start : end+1])
}

func clamp(p float64) float64 { return max(0, min(1, p)) }

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
