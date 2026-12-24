// Package verdict decides step and test results. The order is fixed: infrastructure problems first, then backend
// checks (which no model can override), then step scores.
package verdict

import (
	"fmt"
	"strings"

	"github.com/mohammednawas8/kite/internal/spec"
)

type Verdict string

const (
	Passed     Verdict = "PASSED"
	Failed     Verdict = "FAILED"
	Uncertain  Verdict = "UNCERTAIN"   // steps only
	InfraError Verdict = "INFRA_ERROR" // tests only
)

type Step struct {
	Index       int
	Verdict     Verdict
	Probability *float64
	Note        string
}

// Check is the outcome of one backend check.
type Check struct {
	Hook       string         `json:"hook"`
	Passed     bool           `json:"passed"`
	Mismatches []string       `json:"mismatches"`
	Actual     map[string]any `json:"actual"`
}

func JudgeStep(probability float64, t spec.Thresholds) Verdict {
	switch {
	case probability >= t.Pass:
		return Passed
	case probability <= t.Fail:
		return Failed
	}
	return Uncertain
}

// JudgeTest returns the test's result and why it did not pass.
func JudgeTest(steps []Step, checks []Check, infraError, stopReason string) (Verdict, []string) {
	if infraError != "" {
		return InfraError, []string{infraError}
	}
	reasons := []string{}
	for _, c := range checks {
		if !c.Passed {
			reasons = append(reasons, fmt.Sprintf("Check '%s' failed: %s", c.Hook, strings.Join(c.Mismatches, "; ")))
		}
	}
	for _, s := range steps {
		if s.Verdict == Passed {
			continue
		}
		reason := fmt.Sprintf("Step %d %s", s.Index, strings.ToLower(string(s.Verdict)))
		if s.Probability != nil {
			reason += fmt.Sprintf(" (score %.2f)", *s.Probability)
		}
		if s.Note != "" {
			reason += ": " + s.Note
		}
		reasons = append(reasons, reason)
	}
	if stopReason != "" {
		reasons = append(reasons, stopReason)
	} else if len(steps) == 0 {
		reasons = append(reasons, "No steps ran")
	}
	if len(reasons) == 0 {
		return Passed, reasons
	}
	return Failed, reasons
}
