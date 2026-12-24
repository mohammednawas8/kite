package verdict

import (
	"testing"

	"github.com/mohammednawas8/kite/internal/spec"
)

func TestJudgeStep(t *testing.T) {
	for p, want := range map[float64]Verdict{0.95: Passed, 0.2: Failed, 0.6: Uncertain} {
		if got := JudgeStep(p, spec.Thresholds{Pass: 0.95, Fail: 0.2}); got != want {
			t.Errorf("%v: got %s, want %s", p, got, want)
		}
	}
}

func TestJudgeTest(t *testing.T) {
	high, low := 0.99, 0.6
	pass, unsure := Step{1, Passed, &high, ""}, Step{2, Uncertain, &low, "why"}
	good, bad := Check{Hook: "get-balance", Passed: true}, Check{Hook: "get-balance", Mismatches: []string{"available: expected 300, got 500"}}
	for name, c := range map[string]struct {
		steps       []Step
		checks      []Check
		infra, stop string
		want        Verdict
		reason      string
	}{
		"all good":                                    {[]Step{pass}, []Check{good}, "", "", Passed, ""},
		"a failed check beats passing steps":          {[]Step{pass}, []Check{bad}, "", "", Failed, "Check 'get-balance' failed: available: expected 300, got 500"},
		"infrastructure errors are not test failures": {nil, nil, "Device: emulator offline", "", InfraError, "Device: emulator offline"},
		"an uncertain step fails":                     {[]Step{pass, unsure}, nil, "", "", Failed, "Step 2 uncertain (score 0.60): why"},
		"nothing ran":                                 {nil, nil, "", "", Failed, "No steps ran"},
		"stopped early":                               {nil, nil, "", "budget used up", Failed, "budget used up"},
	} {
		got, reasons := JudgeTest(c.steps, c.checks, c.infra, c.stop)
		if got != c.want || c.reason == "" && len(reasons) > 0 || c.reason != "" && (len(reasons) != 1 || reasons[0] != c.reason) {
			t.Errorf("%s: got %s %q", name, got, reasons)
		}
	}
}
