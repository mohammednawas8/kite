// Command kite runs AI-driven E2E tests for Android and iOS.
package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/driver/agentdevice"
	"github.com/mohammednawas8/kite/internal/driver/fake"
	"github.com/mohammednawas8/kite/internal/models"
	"github.com/mohammednawas8/kite/internal/planner"
	"github.com/mohammednawas8/kite/internal/reporter"
	"github.com/mohammednawas8/kite/internal/runner"
	"github.com/mohammednawas8/kite/internal/spec"
	"github.com/mohammednawas8/kite/internal/verdict"
)

// version is set by the release build.
var version = "dev"

const help = `kite %s: AI-driven E2E tests for Android and iOS (local runs)

Usage:
  kite run [test-key ...] [options]   Run tests (all tests for the platform when no key or label is given)
  kite plan <test-key> [--force]      Create or refresh a test's saved plan without running it
  kite list [--label <label>]         List tests
  kite report merge --out <dir> <results-dir> ...
                                      Join the results of several machines into one report and one exit code
  kite --version

Options:
  --config <path>       Config file (default: ./kite.yaml)
  --label <label>       Only tests with this label (e.g. smoke, android-regression)
  --platform <p>        android or ios (default: platform in kite.yaml)
  --device <name>       Emulator/simulator name (default: device in kite.yaml)
  --serial <id>         Use this running device (e.g. emulator-5554), whatever its name; for CI, where something
                        else has already started the emulator
  --driver <name>       agent-device (default) or fake (built-in demo app, no device needed)
  --models <name>       llm, jev or heuristic (overrides models.decision)
  --parallel <n>        Run on n Android emulators at once; Kite starts n copies of the device and stops them after.
                        With --serial, that device is one of the n and Kite starts n-1 copies
  --queue github        In GitHub Actions: share the tests with the other runners of the same workflow run,
                        each test going to whichever runner is free first (needs GITHUB_TOKEN with contents: write)
  --replan              Ignore saved plans and plan again

Exit codes: 0 all passed · 1 a test failed · 2 infrastructure or usage error
`

// usageError is a mistake in the command line.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

func main() {
	code, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "kite: %v\n", err)
		var usage *usageError
		if errors.As(err, &usage) {
			fmt.Fprintf(os.Stderr, "\n"+help, version)
		}
		code = 2 // Never 1, so CI does not read a crash as a failed test.
	}
	os.Exit(code)
}

var (
	valueOptions = []string{"--config", "--label", "--platform", "--device", "--serial", "--driver", "--models", "--parallel", "--queue", "--out"}
	flagOptions  = []string{"--replan", "--force"}
)

type cli struct {
	args    []string
	options map[string]string
	flags   map[string]bool
	config  *spec.Config
}

func run(args []string) (int, error) {
	command := "help"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch command {
	case "help", "--help", "-h":
		fmt.Printf(help, version)
		return 0, nil
	case "version", "--version":
		fmt.Println("kite", version)
		return 0, nil
	}
	commands := map[string]func(*cli) (int, error){"run": (*cli).run, "plan": (*cli).plan, "list": (*cli).list, "report": (*cli).report}
	do, ok := commands[command]
	if !ok {
		return 0, usagef("Unknown command '%s'", command)
	}
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		fmt.Printf(help, version)
		return 0, nil
	}
	c, err := parse(args)
	if err != nil {
		return 0, err
	}
	if c.config, err = spec.LoadConfig(c.option("--config", spec.ConfigFile)); err != nil {
		return 0, err
	}
	return do(c)
}

func parse(args []string) (*cli, error) {
	c := &cli{options: map[string]string{}, flags: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case slices.Contains(flagOptions, arg):
			c.flags[arg] = true
		case slices.Contains(valueOptions, arg):
			if i++; i == len(args) {
				return nil, usagef("%s needs a value", arg)
			}
			c.options[arg] = args[i]
		case strings.HasPrefix(arg, "--"):
			return nil, usagef("Unknown option '%s'", arg)
		default:
			c.args = append(c.args, arg)
		}
	}
	return c, nil
}

func (c *cli) option(name, fallback string) string {
	if v, ok := c.options[name]; ok {
		return v
	}
	return fallback
}

func (c *cli) platform() (driver.Platform, error) {
	p, err := driver.ParsePlatform(c.option("--platform", c.config.Platform))
	if err != nil {
		return "", usagef("%v", err)
	}
	return p, nil
}

// tests are the ones selected by keys and --label.
func (c *cli) tests(keys []string) ([]*spec.Test, error) {
	all, err := spec.LoadAll(c.config.TestsDir)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if !slices.ContainsFunc(all, func(t *spec.Test) bool { return t.Key == key }) {
			return nil, usagef("No test with key %s in %s", key, c.config.TestsDir)
		}
	}
	label, labelled := c.options["--label"]
	return slices.DeleteFunc(all, func(t *spec.Test) bool {
		return len(keys) > 0 && !slices.Contains(keys, t.Key) || labelled && !t.HasLabel(label)
	}), nil
}

func (c *cli) testsOn(platform driver.Platform, keys []string) ([]*spec.Test, error) {
	tests, err := c.tests(keys)
	return slices.DeleteFunc(tests, func(t *spec.Test) bool { return !t.RunsOn(string(platform)) }), err
}

func (c *cli) list() (int, error) {
	tests, err := c.tests(c.args)
	for _, t := range tests {
		fmt.Printf("%-40s %s\n", t.Key, strings.Join(t.Labels, ","))
	}
	return 0, err
}

func (c *cli) plan() (int, error) {
	if len(c.args) != 1 {
		return 0, usagef("kite plan needs exactly one test key")
	}
	tests, err := c.tests(c.args)
	if err != nil {
		return 0, err
	}
	if len(tests) != 1 {
		return 0, usagef("%d tests match %s", len(tests), c.args[0])
	}
	set, err := models.Create(c.config, c.options["--models"])
	if err != nil {
		return 0, err
	}
	p := planner.Planner{Model: set.Planner, Dir: c.config.TestsDir}
	plan, reason, err := p.PlanFor(tests[0], c.config.App.Version, spec.VariablesIn(tests[0].Instructions), c.flags["--force"])
	if err != nil {
		return 0, err
	}
	fmt.Printf("Plan for %s (%s):\n", c.args[0], reason)
	for _, s := range plan.Steps {
		fmt.Printf("  %d. %s\n     expect: %s\n", s.Index, s.Goal, s.ExpectedOutcome)
		if s.InputText != "" {
			fmt.Printf("     input: %s\n", s.InputText)
		}
	}
	return 0, nil
}

func (c *cli) report() (int, error) {
	out := c.options["--out"]
	if len(c.args) == 0 || c.args[0] != "merge" || out == "" {
		return 0, usagef("Use: kite report merge --out <dir> <results-dir> ...")
	}
	platform, err := c.platform()
	if err != nil {
		return 0, err
	}
	inputs := slices.DeleteFunc(slices.Clone(c.args[1:]), func(path string) bool {
		info, err := os.Stat(path)
		return err != nil || !info.IsDir()
	})
	// The folders are not test keys; which tests were expected comes from --label alone.
	tests, err := c.testsOn(platform, nil)
	if err != nil {
		return 0, err
	}
	expected := map[string]string{}
	for _, t := range tests {
		expected[t.Key] = t.Name
	}
	results, err := reporter.Merge(inputs, out, expected, string(platform))
	if err != nil {
		return 0, err
	}
	counts := map[verdict.Verdict]int{}
	for _, r := range results {
		counts[r.Verdict]++
	}
	fmt.Printf("%d/%d passed, %d failed, %d infra errors. Report: %s/index.html\n", counts[verdict.Passed], len(results), counts[verdict.Failed], counts[verdict.InfraError], out)
	return exitCode(results), nil
}

func exitCode(results []reporter.Run) int {
	code := 0
	for _, r := range results {
		if r.Verdict == verdict.InfraError {
			return 2
		} else if r.Verdict == verdict.Failed {
			code = 1
		}
	}
	return code
}

// workerCount: never more workers than tests, since an idle emulator costs boot time and memory for nothing.
func workerCount(requested, tests int) int { return min(requested, tests) }

func (c *cli) run() (int, error) {
	platform, err := c.platform()
	if err != nil {
		return 0, err
	}
	tests, err := c.testsOn(platform, c.args)
	if err != nil {
		return 0, err
	}
	if len(tests) == 0 {
		fmt.Printf("No tests to run for %s.\n", platform)
		return 0, nil
	}
	config := c.config
	config.Device = c.option("--device", config.Device)

	var device driver.Driver
	driverName := c.option("--driver", config.Driver)
	switch driverName {
	case "agent-device":
		device = agentdevice.New(config.AgentDevice.Binary)
	case "fake":
		device = fake.New()
	default:
		return 0, usagef("Unknown driver '%s' (use agent-device or fake)", driverName)
	}
	set, err := models.Create(config, c.options["--models"])
	if err != nil {
		return 0, err
	}
	workers := config.Parallel
	if value, ok := c.options["--parallel"]; ok {
		if workers, err = strconv.Atoi(value); err != nil || workers < 1 {
			return 0, usagef("--parallel must be a whole number of at least 1, not '%s'", value)
		}
	}
	workers = workerCount(workers, len(tests))

	suite := &runner.Suite{OutputDir: config.OutputDir, Progress: say(""), Retries: config.Retries, Replan: c.flags["--replan"]}
	switch queue, ok := c.options["--queue"]; {
	case ok && queue == "github":
		if suite.Queue, err = runner.GitRefQueueFromEnv(runner.ByPriority(tests)); err != nil {
			return 0, usagef("%v", err)
		}
	case ok:
		return 0, usagef("Unknown queue '%s' (use github)", queue)
	}
	on := func(serial, prefix string) *runner.TestRunner {
		return &runner.TestRunner{Config: config, Driver: device, Models: set, Progress: say(prefix), Serial: serial}
	}

	serial := c.options["--serial"]
	switch {
	case workers == 1:
		suite.Runners = []*runner.TestRunner{on(serial, "")}
	case driverName == "fake":
		// The fake driver has no devices to start, so a dry run can still exercise the worker pool.
		for i := range workers {
			suite.Runners = append(suite.Runners, on("", fmt.Sprintf("[fake-%d] ", i+1)))
		}
	case platform != driver.Android:
		return 0, usagef("--parallel above 1 works on Android only for now")
	case config.Device == "":
		return 0, usagef("parallel needs 'device:' in kite.yaml, the emulator to copy")
	default:
		// A device already running (--serial, e.g. booted by CI) is the first worker; Kite starts the rest.
		var serials []string
		if serial != "" {
			serials = append(serials, serial)
		}
		emulators := &runner.Emulators{AVD: config.Device, Headless: os.Getenv("CI") != "", Avoid: device.ClaimedDevices}
		defer emulators.Close()
		fmt.Printf("Starting %d copies of emulator %s...\n", workers-len(serials), config.Device)
		started, err := emulators.Start(workers - len(serials))
		if err != nil {
			return 0, err
		}
		serials = append(serials, started...)
		fmt.Println("Ready:", strings.Join(serials, ", "))
		for _, s := range serials {
			suite.Runners = append(suite.Runners, on(s, "["+s+"] "))
		}
		// A crashed or frozen copy is swapped for a fresh one, so the run keeps its speed.
		suite.Replace = func(broken *runner.TestRunner) *runner.TestRunner {
			if fresh := emulators.Replace(broken.Serial); fresh != "" {
				return on(fresh, "["+fresh+"] ")
			}
			return nil
		}
	}
	result, err := suite.Run(tests, platform)
	return exitCode(result.Results), err
}

func say(prefix string) runner.Progress {
	return func(message string) { fmt.Println(prefix + message) }
}
