// Package hooks runs setup, check and teardown hooks. A hook is any command registered in kite.yaml. Kite passes it:
//   - KITE_HOOK: the hook name
//   - KITE_PARAMS: the hook's parameters as JSON, plus one KITE_PARAM_<NAME> variable per parameter
//   - KITE_VARS: all variables so far as JSON, plus one KITE_VAR_<NAME> per variable
//
// The hook prints a JSON object on stdout. For setup hooks its top-level values become variables
// (e.g. {"phone_number": "+971500000001"} makes {{phone_number}} available). For checks it is compared with `expect`.
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/mohammednawas8/kite/internal/jsonv"
	"github.com/mohammednawas8/kite/internal/spec"
	"github.com/mohammednawas8/kite/internal/verdict"
)

// Error is a hook that could not run or did not do its job.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

type Runner struct {
	// Commands maps hook names to shell commands.
	Commands map[string]string
	Dir      string
}

const timeout = 60 * time.Second

type Outcome struct {
	Hook    string
	OK      bool
	Message string
	// Output is what the hook printed: its top-level JSON values. For setup hooks these became {{variables}}.
	Output map[string]string
	Took   time.Duration
}

// Setup runs hooks in order and adds what they print to vars. Any failure stops the test, since the test data isn't
// ready; the outcomes then end with the hook that broke, so the report can show it.
func (r *Runner) Setup(calls []spec.HookCall, vars spec.Variables) ([]Outcome, error) {
	var outcomes []Outcome
	for _, call := range calls {
		started := time.Now()
		output, err := r.run(call.Name, call.Params, vars)
		if err != nil {
			return append(outcomes, Outcome{Hook: call.Name, Message: err.Error(), Took: time.Since(started)}), err
		}
		set := values(output)
		for k, v := range set {
			vars[k] = v
		}
		outcomes = append(outcomes, Outcome{call.Name, true, "set " + spec.Names(set), set, time.Since(started)})
	}
	return outcomes, nil
}

// Checks runs backend checks. A check that can't run is reported as a failed check, never skipped silently.
func (r *Runner) Checks(checks []spec.Check, vars spec.Variables) ([]verdict.Check, error) {
	var results []verdict.Check
	for _, check := range checks {
		result := verdict.Check{Hook: check.Hook, Mismatches: []string{}, Actual: map[string]any{}}
		output, err := r.run(check.Hook, check.Params, vars)
		var broken *Error
		if errors.As(err, &broken) {
			result.Mismatches = append(result.Mismatches, broken.Msg)
			results = append(results, result)
			continue
		} else if err != nil {
			return results, err
		}
		result.Actual = output.Object()
		for _, expect := range check.Expect {
			wanted, err := resolve(expect.Value, vars)
			if err != nil {
				return results, err
			}
			if actual := output.Get(strings.Split(expect.Name, ".")...); !matches(actual, wanted) {
				got := "nothing"
				if actual.Exists() {
					got = actual.String()
				}
				result.Mismatches = append(result.Mismatches, fmt.Sprintf("%s: expected %v, got %s", expect.Name, wanted, got))
			}
		}
		result.Passed = len(result.Mismatches) == 0
		results = append(results, result)
	}
	return results, nil
}

// Teardown never fails: cleanup problems are reported but must not hide the test's own result.
func (r *Runner) Teardown(calls []spec.HookCall, vars spec.Variables) []Outcome {
	var outcomes []Outcome
	for _, call := range calls {
		started := time.Now()
		output, err := r.run(call.Name, call.Params, vars)
		o := Outcome{Hook: call.Name, OK: err == nil, Message: "ok", Took: time.Since(started)}
		if err != nil {
			o.Message = err.Error()
		} else {
			o.Output = values(output)
		}
		outcomes = append(outcomes, o)
	}
	return outcomes
}

func values(output jsonv.V) map[string]string {
	set := map[string]string{}
	for k, v := range output.Object() {
		switch v.(type) {
		case map[string]any, []any:
		default:
			set[k] = output.Get(k).Text("null")
		}
	}
	return set
}

func resolve(value any, vars spec.Variables) (any, error) {
	if s, ok := value.(string); ok {
		return vars.Interpolate(s)
	}
	return value, nil
}

func (r *Runner) run(name string, params spec.Fields, vars spec.Variables) (jsonv.V, error) {
	none := jsonv.V{}
	command, ok := r.Commands[name]
	if !ok {
		return none, errorf("Hook '%s' is not registered in kite.yaml (known: %s)", name, spec.Names(r.Commands))
	}
	resolved := map[string]any{}
	env := append(os.Environ(), "KITE_HOOK="+name)
	for _, p := range params {
		value, err := resolve(p.Value, vars)
		if err != nil {
			return none, err
		}
		resolved[p.Name] = value
		text := ""
		if value != nil {
			text = fmt.Sprint(value)
		}
		env = append(env, "KITE_PARAM_"+envName(p.Name)+"="+text)
	}
	for k, v := range vars {
		env = append(env, "KITE_VAR_"+envName(k)+"="+v)
	}
	paramsJSON, err := json.Marshal(resolved)
	if err != nil {
		return none, errorf("Hook '%s': %v", name, err)
	}
	varsJSON, _ := json.Marshal(vars)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir, cmd.Env = r.Dir, append(env, "KITE_PARAMS="+string(paramsJSON), "KITE_VARS="+string(varsJSON))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// Something the hook started in the background may hold the pipes open; don't wait for it.
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return none, errorf("Hook '%s' timed out after %.0fs", name, timeout.Seconds())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		message := strings.TrimSpace(stderr.String())
		return none, errorf("Hook '%s' exited with %d: %s", name, exit.ExitCode(), message[:min(len(message), 500)])
	} else if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return none, errorf("Hook '%s' could not run: %v", name, err)
	}
	text := strings.TrimSpace(stdout.String())
	if text == "" {
		text = "{}"
	}
	output, err := jsonv.Parse(text)
	if err != nil || output.Object() == nil {
		return none, errorf("Hook '%s' must print a JSON object, got: %s", name, text[:min(len(text), 200)])
	}
	return output, nil
}

func matches(actual jsonv.V, expected any) bool {
	if actual.IsNull() {
		return expected == nil
	}
	switch e := expected.(type) {
	case int, int64, uint64, float64:
		// By value, not by text: 200 equals 200.0 and "200".
		want, ok1 := new(big.Rat).SetString(fmt.Sprint(e))
		got, ok2 := new(big.Rat).SetString(actual.Text(""))
		return ok1 && ok2 && want.Cmp(got) == 0
	case bool:
		return actual.IsBool() && actual.Bool(!e) == e
	}
	return actual.Text("") == fmt.Sprint(expected)
}

var notEnv = regexp.MustCompile(`[^A-Z0-9]`)

func envName(key string) string { return notEnv.ReplaceAllString(strings.ToUpper(key), "_") }
