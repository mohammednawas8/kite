package models

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/spec"
)

// Heuristic matches words and needs no API key. Good enough for dry runs, demos and tests of the pipeline; not a
// substitute for a real model on a real app.
type Heuristic struct{}

const screenChanges = "The screen changes"

var (
	sentenceEnd = regexp.MustCompile(`[.!?]\s+`)
	verify      = regexp.MustCompile(`(?i)^(?:check|verify|confirm|ensure)\s+(?:that\s+)?(.+)$`)
	inputText   = regexp.MustCompile(`\{\{\s*[A-Za-z0-9_.-]+\s*}}`)
	quoted      = regexp.MustCompile(`"([^"]+)"`)
	braces      = regexp.MustCompile(`\{\{[^}]*}}`)
	notWord     = regexp.MustCompile(`[^a-z0-9]+`)
	stopWords   = strings.Fields("the a an and or to of on in with is are be that this tap press enter type fill check verify confirm " +
		"screen shows show visible displayed into field button then it its for your")
	tappable = []driver.Role{driver.Button, driver.Link, driver.Tab, driver.Switch, driver.Checkbox, driver.List}
)

func (Heuristic) ID() string        { return "heuristic" }
func (Heuristic) PlannerID() string { return "heuristic" }
func (Heuristic) Costly() bool      { return false }

func (Heuristic) Plan(_, instructions string, _ []string) ([]spec.Step, error) {
	var steps []spec.Step
	for line := range strings.SplitSeq(instructions, "\n") {
		line = sentenceEnd.ReplaceAllStringFunc(line, func(end string) string { return end[:1] + "\n" })
		for sentence := range strings.SplitSeq(line, "\n") {
			sentence = strings.TrimRight(strings.TrimSpace(sentence), ".")
			if strings.TrimSpace(sentence) == "" {
				continue
			}
			step := spec.Step{Index: len(steps) + 1, Goal: sentence, ExpectedOutcome: screenChanges + " after: " + sentence}
			if m := verify.FindStringSubmatch(sentence); m != nil {
				step.ExpectedOutcome = strings.TrimSpace(m[1])
			}
			if m := inputText.FindString(sentence); m != "" {
				step.InputText = m
			} else if m := quoted.FindStringSubmatch(sentence); m != nil {
				step.InputText = m[1]
			}
			steps = append(steps, step)
		}
	}
	return steps, nil
}

func (h Heuristic) Decide(r DecisionRequest) (Decision, error) {
	goal, input := words(r.Step.Goal), r.Step.InputText
	typed := slices.ContainsFunc(r.History, func(s string) bool { return strings.HasPrefix(s, "type") })
	decide := func(a driver.Action, confidence float64, why string) (Decision, error) {
		return Decision{Action: &a, Confidence: confidence, Reasoning: why, Model: h.ID()}, nil
	}
	// best is the element sharing the most words with the goal, the first one on a tie.
	best := func(keep func(driver.Element) bool) (found *driver.Element, score int) {
		for i, e := range r.Screen.Elements {
			if e.Hidden || !keep(e) {
				continue
			}
			if n := overlap(goal, e); found == nil || n > score {
				found, score = &r.Screen.Elements[i], n
			}
		}
		return
	}

	// 1. Type the step's text into the best-matching field that doesn't have it yet.
	if input != "" && !typed {
		if field, _ := best(func(e driver.Element) bool { return e.Editable }); field != nil && field.Text != input {
			return decide(driver.Action{Kind: driver.TypeText, Target: field.Ref, Text: input}, 0.9, "type into "+field.TestID)
		}
	}
	// 2. Verification steps with nothing to tap are done when the expected text is visible.
	canTap := func(e driver.Element) bool {
		used := slices.ContainsFunc(r.History, func(s string) bool { return strings.Contains(s, e.Ref) })
		return !e.Disabled && !used && slices.Contains(tappable, e.Role)
	}
	if e, score := best(canTap); score > 0 {
		return decide(driver.Action{Kind: driver.Tap, Target: e.Ref}, 0.6+0.1*float64(min(score, 3)), "tap "+e.Text)
	}
	if expectedVisible(r.Step.ExpectedOutcome, r.Screen) >= 0.99 {
		return Decision{Done: true, Confidence: 0.95, Reasoning: "expected text visible", Model: h.ID()}, nil
	}
	// 3. After typing, submit with the screen's first button.
	if typed {
		for _, e := range r.Screen.Elements {
			if !e.Hidden && e.Role == driver.Button && canTap(e) {
				return decide(driver.Action{Kind: driver.Tap, Target: e.Ref}, 0.55, "submit")
			}
		}
	}
	return decide(driver.Action{Kind: driver.Scroll, Direction: "down"}, 0.2, "nothing matched; scrolling")
}

func (h Heuristic) Score(r ScoreRequest) (Score, error) {
	score := Score{Probability: 0.05, Model: h.ID()}
	if strings.HasPrefix(r.Step.ExpectedOutcome, screenChanges) {
		score.Probability = 0.1
		if r.Before != nil && staticSignature(r.Before) != staticSignature(r.After) {
			score.Probability = 0.97
		}
	} else if visible := expectedVisible(r.Step.ExpectedOutcome, r.After); visible >= 0.99 {
		score.Probability = 0.97
	} else if visible >= 0.5 {
		score.Probability = 0.6
	}
	return score, nil
}

func (Heuristic) Explain(f Failure) (string, error) {
	text := ""
	if f.StepGoal != "" {
		text = fmt.Sprintf("The step \"%s\" did not reach \"%s\". ", f.StepGoal, f.StepExpected)
	}
	if len(f.CheckFails) > 0 {
		text += fmt.Sprintf("Backend checks failed: %s. ", strings.Join(f.CheckFails, "; "))
	}
	return text + "(Heuristic explanation; configure an LLM for a real analysis.)", nil
}

// expectedVisible is the share of the expected outcome's words that are on screen.
func expectedVisible(expected string, screen *driver.Screen) float64 {
	wanted := words(expected)
	if len(wanted) == 0 {
		return 0
	}
	onScreen, found := map[string]bool{}, 0
	for _, e := range screen.Elements {
		if !e.Hidden {
			for w := range words(e.Text + " " + e.TestID) {
				onScreen[w] = true
			}
		}
	}
	for w := range wanted {
		if onScreen[w] {
			found++
		}
	}
	return float64(found) / float64(len(wanted))
}

// staticSignature ignores typed text, so typing alone doesn't count as "the screen changed".
func staticSignature(screen *driver.Screen) string {
	var lines []string
	for _, e := range screen.Elements {
		if !e.Hidden && !e.Editable {
			lines = append(lines, fmt.Sprintf("%s|%s|%s", e.Role, e.TestID, e.Text))
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func overlap(goal map[string]bool, e driver.Element) int {
	n := 0
	for w := range words(e.Text + " " + e.TestID) {
		if goal[w] {
			n++
		}
	}
	return n
}

func words(text string) map[string]bool {
	set := map[string]bool{}
	for _, w := range notWord.Split(braces.ReplaceAllString(strings.ToLower(text), " "), -1) {
		if len(w) > 1 && !slices.Contains(stopWords, w) {
			set[w] = true
		}
	}
	return set
}
