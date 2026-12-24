// Package reporter writes report.json and report.html for each test and a summary over all of them.
package reporter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/executor"
	"github.com/mohammednawas8/kite/internal/models"
	"github.com/mohammednawas8/kite/internal/verdict"
)

// Run is everything that happened in one run of a test.
type Run struct {
	Key          string          `json:"key"`
	Name         string          `json:"name"`
	Instructions string          `json:"instructions"`
	Platform     string          `json:"platform"`
	AppVersion   string          `json:"appVersion,omitempty"`
	Verdict      verdict.Verdict `json:"verdict"`
	Reasons      []string        `json:"reasons"`
	Steps        []executor.Step `json:"steps"`
	Checks       []verdict.Check `json:"checks"`
	// Hooks are the setup hooks, then the teardown hooks, in the order they ran.
	Hooks       []Hook   `json:"hooks"`
	Plan        string   `json:"plan"`
	StartedAt   string   `json:"startedAt"`
	Millis      int64    `json:"durationMillis"`
	ModelCalls  int      `json:"modelCalls"`
	VideoFiles  []string `json:"videoFiles"`
	Explanation string   `json:"explanation,omitempty"`
	Dir         string   `json:"dir"`
	// Attempt is 1 for the first run of a test, 2 and up for retries.
	Attempt int `json:"attempt"`
	// Device the test ran on: an emulator id in a parallel run, else the configured name.
	Device string `json:"device,omitempty"`
}

// Hook is one hook run: whether it worked and what it produced. Secret values arrive already shortened.
type Hook struct {
	Phase   string            `json:"phase"`
	Name    string            `json:"name"`
	OK      bool              `json:"ok"`
	Message string            `json:"message"`
	Output  map[string]string `json:"output"`
	Millis  int64             `json:"durationMillis"`
}

func (r *Run) failedStep() *executor.Step {
	for i := range r.Steps {
		if r.Steps[i].Verdict != verdict.Passed {
			return &r.Steps[i]
		}
	}
	return nil
}

// FinalAttempts is the last attempt of each test, in first-run order.
func FinalAttempts(runs []Run) []Run {
	var final []Run
	at := map[string]int{}
	for _, r := range runs {
		if i, ok := at[r.Key]; ok {
			final[i] = r
		} else {
			at[r.Key] = len(final)
			final = append(final, r)
		}
	}
	return final
}

// Explain adds a plain-language explanation to a failed run. It is advice and never changes the verdict.
func Explain(run *Run, explainer models.Explainer, lastScreen *driver.Screen) {
	if run.Verdict == verdict.Passed || explainer == nil {
		return
	}
	f := models.Failure{TestName: run.Name, Instructions: run.Instructions, LastScreen: lastScreen}
	if s := run.failedStep(); s != nil {
		f.StepGoal, f.StepExpected = s.Goal, s.ExpectedOutcome
	}
	for _, s := range run.Steps {
		summary := fmt.Sprintf("%d. %s: %s", s.Index, s.Goal, strings.ToLower(string(s.Verdict)))
		if s.Note != "" {
			summary += " (" + s.Note + ")"
		}
		f.StepSummaries = append(f.StepSummaries, summary)
	}
	for _, c := range run.Checks {
		for _, m := range c.Mismatches {
			f.CheckFails = append(f.CheckFails, c.Hook+": "+m)
		}
	}
	text, err := explainer.Explain(f)
	if err != nil {
		text = "Could not generate an explanation: " + err.Error()
	}
	run.Explanation = text
}

// Write saves the run's report.json and report.html in its folder.
func Write(run Run) error {
	return errors.Join(os.MkdirAll(run.Dir, 0o755), writeJSON(filepath.Join(run.Dir, "report.json"), run),
		os.WriteFile(filepath.Join(run.Dir, "report.html"), []byte(testPage(&run)), 0o644))
}

// WriteSummary saves summary.json and index.html. runs lists every attempt; a test's result is its last one.
func WriteSummary(dir string, runs []Run) error {
	type row struct {
		Key     string          `json:"key"`
		Attempt int             `json:"attempt"`
		Device  string          `json:"device,omitempty"`
		Verdict verdict.Verdict `json:"verdict"`
		Millis  int64           `json:"durationMillis"`
		Reasons []string        `json:"reasons"`
	}
	summary := struct {
		Total            int   `json:"total"`
		Passed           int   `json:"passed"`
		Failed           int   `json:"failed"`
		InfraErrors      int   `json:"infraErrors"`
		PassedAfterRetry int   `json:"passedAfterRetry"`
		Tests            []row `json:"tests"`
	}{Tests: []row{}}
	for _, r := range FinalAttempts(runs) {
		summary.Total++
		switch r.Verdict {
		case verdict.Passed:
			summary.Passed++
			if r.Attempt > 1 {
				summary.PassedAfterRetry++
			}
		case verdict.Failed:
			summary.Failed++
		case verdict.InfraError:
			summary.InfraErrors++
		}
	}
	for _, r := range runs {
		summary.Tests = append(summary.Tests, row{r.Key, r.Attempt, r.Device, r.Verdict, r.Millis, r.Reasons})
	}
	return errors.Join(os.MkdirAll(dir, 0o755), writeJSON(filepath.Join(dir, "summary.json"), summary),
		os.WriteFile(filepath.Join(dir, "index.html"), []byte(summaryPage(dir, runs)), 0o644))
}

func writeJSON(file string, value any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return err
	}
	return os.WriteFile(file, b.Bytes(), 0o644)
}
