// Package runner runs tests from start to finish, on one device or several.
package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/driver"
	"github.com/mohammednawas8/kite/internal/executor"
	"github.com/mohammednawas8/kite/internal/hooks"
	"github.com/mohammednawas8/kite/internal/models"
	"github.com/mohammednawas8/kite/internal/planner"
	"github.com/mohammednawas8/kite/internal/recorder"
	"github.com/mohammednawas8/kite/internal/reporter"
	"github.com/mohammednawas8/kite/internal/spec"
	"github.com/mohammednawas8/kite/internal/verdict"
)

// Progress tells the person running Kite something, as it happens.
type Progress func(message string)

// TestRunner runs one test at a time on one device: setup hooks, plan, device session, steps, checks, verdict,
// teardown, report.
type TestRunner struct {
	Config   *spec.Config
	Driver   driver.Driver
	Models   *models.Set
	Progress Progress
	// Serial is the id of the emulator this runner owns (e.g. emulator-5556), or "" for the configured device.
	Serial string
}

func (r *TestRunner) say(format string, args ...any) { r.Progress(fmt.Sprintf(format, args...)) }

// Run always runs teardown and closes the session. The error is for Kite itself breaking; everything that goes wrong
// with the test, its device or its models is in the result.
func (r *TestRunner) Run(test *spec.Test, platform driver.Platform, runDir string, replan bool, attempt int) (reporter.Run, error) {
	started, c := time.Now(), r.Config
	label, suffix, logged := fmt.Sprintf("%s-%s", test.Key, platform), "", ""
	if attempt > 1 {
		label += fmt.Sprintf("-attempt%d", attempt) // Each retry keeps its own evidence next to the first attempt's.
		suffix, logged = fmt.Sprintf(" attempt %d", attempt), fmt.Sprintf(" (attempt %d)", attempt)
	}
	run := reporter.Run{
		Key: test.Key, Name: test.Name, Instructions: test.Instructions, Platform: string(platform), AppVersion: c.App.Version,
		Steps: []executor.Step{}, Checks: []verdict.Check{}, Hooks: []reporter.Hook{}, VideoFiles: []string{}, Plan: "not planned",
		StartedAt: recorder.Timestamp(started), Dir: filepath.Join(runDir, label), Attempt: attempt, Device: r.Serial,
	}
	if run.Device == "" {
		run.Device = c.Device
	}
	rec, err := recorder.New(run.Dir)
	if err != nil {
		return run, err
	}
	hookRunner := &hooks.Runner{Commands: c.Hooks, Dir: c.BaseDir}
	budget := &models.Budget{Max: c.Limits.MaxLLMCallsPerTest}
	vars := spec.Variables{}
	r.say("> %s (%s)%s", test.Key, platform, suffix)
	rec.Log("test %s on %s started%s", test.Key, platform, logged)

	var result executor.Result
	runErr := func() error {
		outcomes, err := hookRunner.Setup(test.SetupHooks, vars)
		for _, o := range outcomes {
			// Names only: a hook's values can be secrets.
			rec.Log("setup hook %s: %s, %s (%d ms)", o.Hook, okOr(o.OK, "FAILED"), o.Message, o.Took.Milliseconds())
			run.Hooks = append(run.Hooks, hookReport("setup", o))
		}
		if err != nil {
			return err
		}

		known := spec.VariablesIn(test.Instructions)
		for name := range vars {
			known = append(known, name)
		}
		p := planner.Planner{Model: r.Models.Planner, Dir: c.TestsDir}
		plan, reason, err := p.PlanFor(test, c.App.Version, known, replan)
		if err != nil {
			return err
		}
		run.Plan = fmt.Sprintf("%s (%s, %d steps)", reason, plan.CreatedBy, len(plan.Steps))
		r.say("  plan: %s", run.Plan)
		rec.Log("plan: %s", run.Plan)

		build := driver.AppBuild{AppID: c.App.ID, Path: c.App.Path}
		session, err := r.Driver.Start(driver.Device{Platform: platform, Name: c.Device, Serial: r.Serial}, build)
		if err != nil {
			return err
		}
		defer func() {
			recorder.Timed(rec, "stop recording", nothing, func() (any, error) { rec.StopVideo(); return nil, nil })
			if err := saveLog(session.StopLogs(), filepath.Join(run.Dir, "device.log")); err != nil {
				rec.Log("could not save the device logs: %v", err)
			}
			session.Close()
		}()
		if c.App.ReinstallEachTest {
			if _, err := recorder.Timed(rec, "reinstall app "+build.AppID, nothing, func() (any, error) { return nil, session.InstallApp(build) }); err != nil {
				return err
			}
		}
		if _, err := recorder.Timed(rec, "launch app", nothing, func() (any, error) { return nil, session.LaunchApp() }); err != nil {
			return err
		}
		session.StartLogs() // Device logs are evidence; a test never fails for lack of them.
		if c.Recording.Video && r.Driver.RecordsVideo() {
			recorder.Timed(rec, "start recording", nothing, func() (any, error) { rec.StartVideo(session); return nil, nil })
		}

		x := executor.Executor{Router: r.Models.Router, Thresholds: c.Thresholds, Limits: c.Limits}
		result, err = x.Execute(plan, executor.Run{
			TestName: test.Name, Session: session, Vars: vars, Recorder: rec, Budget: budget, Deadline: started.Add(test.Timeout),
		})
		if err != nil {
			return err
		}
		for _, s := range result.Steps {
			line := fmt.Sprintf("  %d. %s -> %s", s.Index, s.Goal, strings.ToLower(string(s.Verdict)))
			if s.Probability != nil {
				line += fmt.Sprintf(" (%.2f)", *s.Probability)
			}
			if len(s.Warnings) > 0 {
				line += fmt.Sprintf(" with %d minor issue(s)", len(s.Warnings))
			}
			r.Progress(line)
		}
		// Backend checks only make sense once the UI flow completed.
		if result.StopReason == "" {
			checks, err := hookRunner.Checks(test.Checks, vars)
			run.Checks = append(run.Checks, checks...)
			return err
		}
		return nil
	}()

	stopReason, infraError, broken := classify(runErr)
	if stopReason == "" {
		stopReason = result.StopReason
	}
	if infraError != "" {
		rec.Log("infra error: %s", infraError)
	}
	if stopReason != "" {
		rec.Log("stopped: %s", stopReason)
	}
	for _, o := range hookRunner.Teardown(test.TeardownHooks, vars) {
		rec.Log("teardown hook %s: %s (%d ms)", o.Hook, okOr(o.OK, "FAILED, "+o.Message), o.Took.Milliseconds())
		run.Hooks = append(run.Hooks, hookReport("teardown", o))
	}
	if broken != nil {
		return run, broken
	}
	for _, check := range run.Checks {
		if check.Passed {
			rec.Log("backend check %s: passed", check.Hook)
		} else {
			rec.Log("backend check %s: FAILED, %s", check.Hook, strings.Join(check.Mismatches, "; "))
		}
	}

	var outcomes []verdict.Step
	for _, s := range result.Steps {
		outcomes = append(outcomes, verdict.Step{Index: s.Index, Verdict: s.Verdict, Probability: s.Probability, Note: s.Note})
	}
	if len(outcomes) > 0 && strings.HasPrefix(stopReason, "Stopped after step") {
		stopReason = "" // The step's own result already says so.
	}
	run.Verdict, run.Reasons = verdict.JudgeTest(outcomes, run.Checks, infraError, stopReason)
	run.Steps = append(run.Steps, result.Steps...)
	run.VideoFiles = append(run.VideoFiles, rec.VideoFiles...)
	run.ModelCalls = budget.Used
	run.Millis = time.Since(started).Milliseconds()
	rec.Log("verdict: %s after %d s, %d paid model calls", strings.Join(append([]string{string(run.Verdict)}, run.Reasons...), "; "), run.Millis/1000, budget.Used)
	reporter.Explain(&run, r.Models.Explainer, result.LastScreen)
	if err := reporter.Write(run); err != nil {
		return run, err
	}
	r.say("  %s in %ds -> %s", run.Verdict, run.Millis/1000, filepath.Join(run.Dir, "report.html"))
	for _, reason := range run.Reasons {
		r.say("    - %s", reason)
	}
	return run, nil
}

// deviceError starts the reason of every infra error that was the device's fault.
const deviceError = "Device: "

// classify sorts what stopped a test: its own limit, the infrastructure, or a bug in Kite.
func classify(err error) (stopReason, infraError string, broken error) {
	var (
		budget *models.BudgetError
		device *driver.Error
		hook   *hooks.Error
		model  *models.Error
		config *spec.Error
	)
	switch {
	case err == nil:
	case errors.As(err, &budget):
		stopReason = err.Error()
	case errors.As(err, &device):
		infraError = deviceError + err.Error()
	case errors.As(err, &hook):
		infraError = "Hook: " + err.Error()
	case errors.As(err, &model):
		infraError = "Model: " + err.Error()
	case errors.As(err, &config):
		infraError = "Config: " + err.Error()
	default:
		broken = err
	}
	return
}

func nothing(any) string { return "" }

func okOr(ok bool, failed string) string {
	if ok {
		return "ok"
	}
	return failed
}

func saveLog(from, to string) error {
	if from == "" {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// secretName: secrets a hook prints (tokens, keys, passwords) are cut short so they never land in a report file.
var secretName = regexp.MustCompile(`(?i)token|secret|password|passcode|key`)

func hookReport(phase string, o hooks.Outcome) reporter.Hook {
	output := map[string]string{}
	for k, v := range o.Output {
		if secretName.MatchString(k) {
			r := []rune(v)
			v = string(r[:min(len(r), 6)]) + "… (hidden)"
		}
		output[k] = v
	}
	return reporter.Hook{Phase: phase, Name: o.Hook, OK: o.OK, Message: o.Message, Output: output, Millis: o.Took.Milliseconds()}
}
