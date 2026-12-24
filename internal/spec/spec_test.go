package spec

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseReadsKiteFields(t *testing.T) {
	got, err := Parse(`
key: business-cashout-android
name: Business Cashout
labels: [android, android-regression]
priority: high
timeout: 90s
setup_hooks:
  - generate-phone-number
  - topup-balance:
      amount: 500
instructions: |-
  Log in with {{phone_number}}.
checks:
  - hook: get-balance
    expect: { available: 300, currency: AED }
`, "")
	if err != nil {
		t.Fatal(err)
	}
	want := &Test{
		Key: "business-cashout-android", Name: "Business Cashout", Labels: []string{"android", "android-regression"}, Priority: High, Timeout: 90 * time.Second,
		SetupHooks:   []HookCall{{Name: "generate-phone-number"}, {"topup-balance", Fields{{"amount", 500}}}},
		Instructions: "Log in with {{phone_number}}.",
		Checks:       []Check{{Hook: "get-balance", Expect: Fields{{"available", 300}, {"currency", "AED"}}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if !got.RunsOn("android") || got.RunsOn("ios") {
		t.Error("the platform comes from the labels")
	}
}

func TestParseDefaults(t *testing.T) {
	got, err := Parse("key: k\nlabels: android\nsetup_hooks: create-user\ninstructions: |-\n  Tap Send.", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "k" || got.Priority != Normal || got.Timeout != DefaultTimeout || len(got.Checks) != 0 {
		t.Errorf("defaults: %+v", got)
	}
	if len(got.Labels) != 1 || len(got.SetupHooks) != 1 || got.SetupHooks[0].Name != "create-user" {
		t.Errorf("a single value works where a list is expected: %+v", got)
	}
}

func TestParseMistakes(t *testing.T) {
	for text, want := range map[string]string{
		"key: k\nname: N": "'instructions' is required",
		"instructions: x": "'key' is required",
		"key: k\ninstructions: x\npriority: urgent":                      "priority must be high, normal or low",
		"key: k\ninstructions: x\ntimeout: soon":                         "invalid duration 'soon'",
		"key: k\ninstructions: x\nchecks: [{hook: h}]":                   "needs an 'expect' map",
		"key: k\ninstructions: x\nsetup_hooks: [{a: {x: 1}, b: {y: 2}}]": "exactly one name",
		"key: k\ninstructions: x\nlabels: [a":                            "invalid YAML",
		"- just\n- a list":                                               "invalid YAML",
	} {
		_, err := Parse(text, "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", text, err, want)
		}
	}
}

func TestVariables(t *testing.T) {
	vars := Variables{"phone_number": "+971500000001"}
	if got, err := vars.Interpolate("Log in with {{ phone_number }}"); err != nil || got != "Log in with +971500000001" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := vars.Interpolate("{{phone_numbr}}"); err == nil || !strings.Contains(err.Error(), "Unknown variable {{phone_numbr}}. Known: [phone_number]") {
		t.Errorf("an unknown variable must fail loudly, got %v", err)
	}
}

func TestDurations(t *testing.T) {
	for text, want := range map[string]time.Duration{"300ms": 300 * time.Millisecond, "5m": 5 * time.Minute, "30": 30 * time.Second, "1h": time.Hour} {
		if got, err := parseDuration(text); err != nil || got != want {
			t.Errorf("%s: got %v, %v", text, got, err)
		}
	}
}

func load(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "kite.yaml")
	if err := os.WriteFile(file, []byte("app:\n  id: com.example.demo\n  version: 1.10\n"+extra), 0o644); err != nil {
		t.Fatal(err)
	}
	return LoadConfig(file)
}

func TestConfigDefaults(t *testing.T) {
	c, err := load(t, "models:\nlimits:\n  max_steps_per_test: 5\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Parallel != 1 || c.Retries != 0 || c.Limits != (Limits{6, 5, 30}) || c.Thresholds != (Thresholds{0.95, 0.2}) || !c.App.ReinstallEachTest || !c.Recording.Video {
		t.Errorf("defaults: %+v", c)
	}
	if c.Models.Decision != "jev" || c.Models.LLM.Model != "claude-haiku-5-5" || c.Models.LLM.PlannerModel != "claude-sonnet-5-5" || !c.Models.ExplainFailures {
		t.Errorf("model defaults: %+v", c.Models)
	}
	if c.App.Version != "1.10" {
		t.Errorf("a version is text, not a number: %s", c.App.Version)
	}
	if c.TestsDir != filepath.Join(c.BaseDir, "e2e/tests") || c.App.Path != "" {
		t.Errorf("paths: %s, %q", c.TestsDir, c.App.Path)
	}
	if c, _ = load(t, "models:\n  llm: {model: gemini-x}\n"); c.Models.LLM.PlannerModel != "gemini-x" {
		t.Error("a Gemini setup plans with the same model, so one key is enough")
	}
}

func TestConfigCounts(t *testing.T) {
	if c, err := load(t, "parallel: 50\nretries: 10\n"); err != nil || c.Parallel != 50 || c.Retries != 10 {
		t.Errorf("%+v, %v", c, err)
	}
	for extra, want := range map[string]string{
		"parallel: 0": "parallel must be a whole number of at least 1", "parallel: -1": "parallel must be a whole number of at least 1",
		"parallel: two": "parallel must be a whole number of at least 1, not 'two'", "retries: 11": "retries must be between 0 and 10",
		"retries: x": "retries must be a whole number", "platform: web": "platform must be android or ios",
		"thresholds: {pass: 0.1}": "thresholds need 0 <= fail < pass <= 1",
	} {
		if _, err := load(t, extra+"\n"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", extra, err)
		}
	}
}

func TestPlanRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := &Plan{TestKey: "k", InstructionsHash: "9323486273a00a89", CreatedBy: "llm:x", Steps: []Step{
		{1, `Enter "200": now`, "yes", "200"}, {2, "Tap 'OK' " + strings.Repeat("and wait ", 40), "null", ""},
	}}
	if err := want.Write(dir); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPlan(dir, "k")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if none, err := ReadPlan(dir, "other"); none != nil || err != nil {
		t.Errorf("no plan is not an error: %v, %v", none, err)
	}
}
