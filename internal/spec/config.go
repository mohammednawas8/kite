package spec

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const ConfigFile = "kite.yaml"

// Config is the project's settings from kite.yaml. Paths are resolved against the folder that holds the file.
type Config struct {
	BaseDir  string `yaml:"-"`
	Platform string `yaml:"platform"`
	Device   string `yaml:"device"`
	App      struct {
		// ID is the Android package name or iOS bundle id.
		ID string `yaml:"id"`
		// Path is the APK or simulator .app to install. When empty, the app must already be installed.
		Path string `yaml:"path"`
		// Version identifies the build in results and plans (e.g. a commit hash).
		Version string `yaml:"version"`
		// ReinstallEachTest makes every test start from a clean app.
		ReinstallEachTest bool `yaml:"reinstall_each_test"`
	} `yaml:"app"`
	TestsDir    string `yaml:"tests_dir"`
	OutputDir   string `yaml:"output_dir"`
	Driver      string `yaml:"driver"`
	AgentDevice struct {
		Binary string `yaml:"binary"`
	} `yaml:"agent_device"`
	Models     Models     `yaml:"models"`
	Thresholds Thresholds `yaml:"thresholds"`
	Limits     Limits     `yaml:"limits"`
	Recording  struct {
		Video bool `yaml:"video"`
	} `yaml:"recording"`
	Hooks map[string]string `yaml:"hooks"`
	// Retries is how many more times a test that failed or hit an infra error is run again.
	Retries int `yaml:"-"`
	// Parallel is how many devices run tests at the same time. Above 1, Kite starts that many copies of Device.
	Parallel int `yaml:"-"`
}

type Models struct {
	// Decision is "jev" (LLM acts, Jev scores), "llm" (LLM does both) or "heuristic" (offline, for dry runs).
	Decision        string `yaml:"decision"`
	ExplainFailures bool   `yaml:"explain_failures"`
	LLM             struct {
		Model        string `yaml:"model"`
		PlannerModel string `yaml:"planner_model"`
		// APIKeyEnv defaults per provider: ANTHROPIC_API_KEY, or GEMINI_API_KEY for gemini-* models.
		APIKeyEnv string `yaml:"api_key_env"`
		BaseURL   string `yaml:"base_url"`
	} `yaml:"llm"`
	Jev struct {
		Endpoint  string `yaml:"endpoint"`
		APIKeyEnv string `yaml:"api_key_env"`
		Model     string `yaml:"model"`
	} `yaml:"jev"`
}

// Thresholds for step scores: at or above Pass passes, at or below Fail fails, anything between escalates.
type Thresholds struct {
	Pass float64 `yaml:"pass"`
	Fail float64 `yaml:"fail"`
}

type Limits struct {
	MaxActionsPerStep int `yaml:"max_actions_per_step"`
	MaxStepsPerTest   int `yaml:"max_steps_per_test"`
	// MaxLLMCallsPerTest is a spending guard: an agent stuck in a loop can't run up a bill.
	MaxLLMCallsPerTest int `yaml:"max_llm_calls_per_test"`
}

func LoadConfig(file string) (*Config, error) {
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, Errorf("Config not found: %s (create one from kite.example.yaml)", file)
	}
	c := &Config{
		Platform: "android", TestsDir: "e2e/tests", OutputDir: "kite-results", Driver: "agent-device",
		Thresholds: Thresholds{Pass: 0.95, Fail: 0.2},
		Limits:     Limits{MaxActionsPerStep: 6, MaxStepsPerTest: 40, MaxLLMCallsPerTest: 30},
		Parallel:   1,
	}
	c.App.ReinstallEachTest, c.Recording.Video = true, true
	c.AgentDevice.Binary = "agent-device"
	c.Models.Decision, c.Models.ExplainFailures = "jev", true
	c.Models.LLM.Model = "claude-haiku-5-5"
	c.Models.Jev.APIKeyEnv, c.Models.Jev.Model = "JEV_API_KEY", "jev-latest"
	// Read apart, so a bad value gets a message that says what is allowed.
	var counts struct{ Retries, Parallel yaml.Node }
	for _, into := range []any{c, &counts} {
		if err := decode(text, into, file); err != nil {
			return nil, err
		}
	}

	if c.App.ID == "" {
		return nil, Errorf("%s: 'app' with an 'id' is required", file)
	}
	c.Platform = strings.ToLower(c.Platform)
	if c.Platform != "android" && c.Platform != "ios" {
		return nil, Errorf("%s: platform must be android or ios", file)
	}
	if t := c.Thresholds; !(0 <= t.Fail && t.Fail < t.Pass && t.Pass <= 1) {
		return nil, Errorf("%s: thresholds need 0 <= fail < pass <= 1", file)
	}
	if n := counts.Retries; !unset(n) {
		c.Retries, err = strconv.Atoi(n.Value)
		if err != nil {
			return nil, Errorf("%s: retries must be a whole number, not '%s'", file, n.Value)
		}
		if c.Retries < 0 || c.Retries > 10 {
			return nil, Errorf("%s: retries must be between 0 and 10, not %d", file, c.Retries)
		}
	}
	if n := counts.Parallel; !unset(n) {
		c.Parallel, err = strconv.Atoi(n.Value)
		if err != nil || c.Parallel < 1 {
			return nil, Errorf("%s: parallel must be a whole number of at least 1, not '%s'", file, n.Value)
		}
	}
	if llm := &c.Models.LLM; llm.PlannerModel == "" {
		llm.PlannerModel = "claude-sonnet-5-5"
		// A Gemini setup shouldn't also need an Anthropic key, so its planner defaults to the same model.
		if strings.HasPrefix(llm.Model, "gemini") {
			llm.PlannerModel = llm.Model
		}
	}

	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	c.BaseDir = filepath.Dir(abs)
	for _, path := range []*string{&c.TestsDir, &c.OutputDir, &c.App.Path} {
		if *path != "" && !filepath.IsAbs(*path) {
			*path = filepath.Join(c.BaseDir, *path)
		}
	}
	return c, nil
}

func unset(n yaml.Node) bool { return n.Kind == 0 || n.Tag == "!!null" }
