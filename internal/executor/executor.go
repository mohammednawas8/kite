// Package executor runs a plan's steps against a device. For each step it loops: read the screen, ask for an action,
// perform it, score the result, until the step passes, fails or runs out of actions.
package executor

import (
	"fmt"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/models"
	"github.com/mohammednawas8/kite/internal/recorder"
	"github.com/mohammednawas8/kite/internal/spec"
	"github.com/mohammednawas8/kite/internal/verdict"
)

type Action struct {
	Description string  `json:"description"`
	Result      string  `json:"result"`
	Model       string  `json:"model"`
	Confidence  float64 `json:"confidence"`
	Escalated   bool    `json:"escalated"`
	Reasoning   string  `json:"reasoning"`
}

type Step struct {
	Index            int             `json:"index"`
	Goal             string          `json:"goal"`
	ExpectedOutcome  string          `json:"expectedOutcome"`
	InputText        string          `json:"inputText,omitempty"`
	Actions          []Action        `json:"actions"`
	Verdict          verdict.Verdict `json:"verdict"`
	Probability      *float64        `json:"probability"`
	ScoredBy         string          `json:"scoredBy,omitempty"`
	ScoreReasoning   string          `json:"scoreReasoning,omitempty"`
	Escalations      int             `json:"escalations"`
	BeforeScreenshot string          `json:"beforeScreenshot,omitempty"`
	AfterScreenshot  string          `json:"afterScreenshot,omitempty"`
	VideoOffset      *float64        `json:"videoOffsetSeconds"`
	Millis           int64           `json:"durationMillis"`
	Note             string          `json:"note,omitempty"`
	// Warnings are minor issues found on a step that still passed.
	Warnings []string `json:"warnings"`
}

type Result struct {
	Steps []Step
	// StopReason is why execution stopped early (failed step, timeout, budget), or "" if every step ran.
	StopReason string
	LastScreen *driver.Screen
}

type Executor struct {
	Router     *models.Router
	Thresholds spec.Thresholds
	Limits     spec.Limits
}

const (
	stuckAfter = 3
	// maxSeenScreens is enough for a long scrolled list; each screen adds up to 40 lines of text to the scoring prompt.
	maxSeenScreens = 6
)

// Run is what the steps of one test share.
type Run struct {
	TestName string
	Session  driver.Session
	Vars     spec.Variables
	Recorder *recorder.Recorder
	Budget   *models.Budget
	Deadline time.Time
}

func (x *Executor) Execute(plan *spec.Plan, run Run) (Result, error) {
	var result Result
	for _, step := range plan.Steps {
		if len(result.Steps) >= x.Limits.MaxStepsPerTest {
			result.StopReason = fmt.Sprintf("Stopped: more than %d steps", x.Limits.MaxStepsPerTest)
			return result, nil
		}
		if time.Now().After(run.Deadline) {
			result.StopReason = fmt.Sprintf("Timed out before step %d", step.Index)
			return result, nil
		}
		done, screen, err := x.runStep(step, run)
		if err != nil {
			return Result{}, err
		}
		result.Steps, result.LastScreen = append(result.Steps, done), screen
		if done.Verdict != verdict.Passed {
			result.StopReason = fmt.Sprintf("Stopped after step %d", step.Index)
			return result, nil
		}
	}
	return result, nil
}

func (x *Executor) runStep(step spec.Step, run Run) (Step, *driver.Screen, error) {
	started, rec := time.Now(), run.Recorder
	fail := func(err error) (Step, *driver.Screen, error) { return Step{}, nil, err }
	for _, text := range []*string{&step.InputText, &step.Goal, &step.ExpectedOutcome} {
		filled, err := run.Vars.Interpolate(*text)
		if err != nil {
			return fail(err)
		}
		*text = filled
	}
	tag := fmt.Sprintf("step %d", step.Index)
	rec.Log("%s: %s | expect: %s", tag, step.Goal, step.ExpectedOutcome)
	run.Session.MarkLogs(fmt.Sprintf("Kite step %d: %s", step.Index, step.Goal))

	readScreen := func() (*driver.Screen, error) {
		return recorder.Timed(rec, tag+" read screen", func(s *driver.Screen) string { return fmt.Sprintf("%d elements", len(s.Elements)) }, run.Session.ReadScreen)
	}
	before, err := readScreen()
	if err != nil {
		return fail(err)
	}
	out := Step{
		Index: step.Index, Goal: step.Goal, ExpectedOutcome: step.ExpectedOutcome, InputText: step.InputText, Actions: []Action{},
		Verdict: verdict.Uncertain, BeforeScreenshot: rec.SaveScreen(step.Index, "before", before), VideoOffset: rec.VideoOffset(),
	}
	current := before
	var history []string
	timesSeen := map[string]int{}
	// reached holds the distinct screens this step's actions led to, oldest first. The scorer gets the ones between the
	// step's first screen and the current one, so an outcome spread over a scrolled list still counts.
	var reached []*driver.Screen
	seenBefore := func() []*driver.Screen {
		var seen []*driver.Screen
		for _, s := range reached {
			if sig := s.Signature(); sig != current.Signature() && sig != before.Signature() {
				seen = append(seen, s)
			}
		}
		return seen[max(0, len(seen)-maxSeenScreens):]
	}
	take := func(s models.Score) {
		out.Probability, out.ScoredBy, out.ScoreReasoning, out.Warnings = &s.Probability, s.Model, s.Reasoning, s.MinorIssues
		out.Verdict = verdict.JudgeStep(s.Probability, x.Thresholds)
	}
	score := func() error {
		scored, err := recorder.Timed(rec, tag+" score", describeScore, func() (models.Routed[models.Score], error) {
			return x.Router.Score(models.ScoreRequest{
				Step: step, Before: before, After: current, ActionsTaken: history, TestName: run.TestName, Seen: seenBefore(),
			}, run.Budget)
		})
		if err != nil {
			return err
		}
		if scored.Escalated {
			out.Escalations++
		}
		take(scored.Value)
		return nil
	}

	// A step that only checks something needs no action: ask the cheap scorer first and skip the LLM when the outcome is
	// already on screen. Steps that type text always need an action, so they skip this.
	if step.InputText == "" {
		cheap, _ := recorder.Timed(rec, tag+" pre-check", func(s *models.Score) string {
			if s == nil {
				return "skipped"
			}
			return fmt.Sprintf("%s scored %.2f", s.Model, s.Probability)
		}, func() (*models.Score, error) {
			return x.Router.ScoreIfCheap(models.ScoreRequest{Step: step, Before: before, After: before, TestName: run.TestName}), nil
		})
		if cheap != nil && verdict.JudgeStep(cheap.Probability, x.Thresholds) == verdict.Passed {
			take(*cheap)
		}
	}

	doneRejected := false
	for attempt := 1; attempt <= x.Limits.MaxActionsPerStep && out.Verdict != verdict.Passed; attempt++ {
		if time.Now().After(run.Deadline) {
			out.Note, out.Verdict = "test timed out", verdict.Failed
			break
		}
		decided, err := recorder.Timed(rec, tag+" decide", func(d models.Routed[models.Decision]) string { return describeDecision(d, current) },
			func() (models.Routed[models.Decision], error) {
				return x.Router.Decide(models.DecisionRequest{Step: step, Screen: current, History: history}, run.Budget)
			})
		if err != nil {
			return fail(err)
		}
		decision := decided.Value
		if decided.Escalated {
			out.Escalations++
		}

		if decision.Done {
			if err := score(); err != nil {
				return fail(err)
			}
			if out.Verdict != verdict.Passed && !doneRejected {
				// One second chance: a cheap model sometimes says "done" with a system sheet still covering the screen.
				doneRejected = true
				history = append(history, "you answered done, but a check found the expected outcome is not on screen yet; take another action")
				continue
			}
			if out.Verdict != verdict.Passed {
				out.Note = fmt.Sprintf("model said the step was done, but the score was %.2f", *out.Probability)
			}
			break
		}
		if decision.Action == nil {
			out.Verdict, out.Note = verdict.Failed, "no valid action found on this screen"
			break
		}

		action, description, actionStarted := *decision.Action, decision.Action.Describe(current), time.Now()
		outcome, err := recorder.Timed(rec, tag+" action: "+description+" ->", driver.Result.String,
			func() (driver.Result, error) { return run.Session.Perform(action) })
		if err != nil {
			return fail(err)
		}
		out.Actions = append(out.Actions, Action{description, outcome.String(), decision.Model, decision.Confidence, decided.Escalated, decision.Reasoning})
		if outcome.Status == driver.Done {
			history = append(history, description)
		} else {
			history = append(history, fmt.Sprintf("%s (%s)", description, outcome))
		}
		entry := recorder.Action{
			Step: step.Index, Action: description, Text: action.Text, Result: outcome.String(), Model: decision.Model, Confidence: decision.Confidence,
			Escalated: decided.Escalated, At: recorder.Timestamp(actionStarted), VideoOffset: rec.VideoOffset(), Millis: time.Since(actionStarted).Milliseconds(),
		}
		if e := current.Find(action.Target); e != nil {
			entry.ElementKey = e.StableKey()
		}
		rec.LogAction(entry)

		if current, err = readScreen(); err != nil {
			return fail(err)
		}
		signature := current.Signature()
		if timesSeen[signature]++; timesSeen[signature] == 1 {
			reached = append(reached, current)
		}
		// Score even when the action reported a failure: a "failed" type often did enter the text and move the app on.
		if err := score(); err != nil {
			return fail(err)
		}
		if out.Verdict == verdict.Passed {
			break
		}
		if times := timesSeen[signature]; times >= stuckAfter {
			// Not an app freeze: nothing Kite did moved the app towards the expected outcome. A clear fail speaks for
			// itself (its score and reason); the note only explains why a step the check was unsure about stopped.
			if out.Verdict == verdict.Uncertain {
				out.Note = fmt.Sprintf("no progress: the screen stayed the same over %d actions; the last check scored %.2f, below the %.2f needed to pass",
					times, *out.Probability, x.Thresholds.Pass)
			}
			out.Verdict = verdict.Failed
			break
		}
		if attempt == x.Limits.MaxActionsPerStep {
			out.Note, out.Verdict = fmt.Sprintf("expected outcome not reached after %d actions", attempt), verdict.Failed
		}
	}

	out.AfterScreenshot = rec.SaveScreen(step.Index, "after", current)
	out.Millis = time.Since(started).Milliseconds()
	line := tag + " " + string(out.Verdict)
	if out.Probability != nil {
		line += fmt.Sprintf(" (%.2f)", *out.Probability)
	}
	if out.Note != "" {
		line += ": " + out.Note
	}
	rec.Log("%s in %d ms", line, out.Millis)
	if out.Verdict == verdict.Passed {
		for _, w := range out.Warnings {
			rec.Log("%s MINOR: %s", tag, w)
		}
	} else {
		out.Warnings = nil // Only a passing step has "minor" issues; on a failed step the failure is what matters.
		rec.Log("%s MAJOR: %s", tag, out.Problem())
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	return out, current, nil
}

// Problem says what went wrong on a step that did not pass.
func (s *Step) Problem() string {
	switch {
	case s.Note != "":
		return s.Note
	case s.ScoreReasoning != "":
		return s.ScoreReasoning
	}
	return "expected outcome not reached"
}

func describeScore(s models.Routed[models.Score]) string {
	text := fmt.Sprintf("%s scored %.2f", s.Value.Model, s.Value.Probability)
	if s.Escalated {
		text += " [escalated: " + s.PrimaryNote + "]"
	}
	if s.Value.Reasoning != "" {
		text += ": " + s.Value.Reasoning
	}
	return text
}

func describeDecision(d models.Routed[models.Decision], screen *driver.Screen) string {
	what := "no valid action"
	if d.Value.Done {
		what = "done"
	} else if d.Value.Action != nil {
		what = d.Value.Action.Describe(screen)
	}
	text := d.Value.Model + " -> " + what
	if d.Escalated {
		text += " [escalated]"
	}
	return strings.TrimSpace(text)
}
