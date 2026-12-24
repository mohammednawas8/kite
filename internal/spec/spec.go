// Package spec reads Kite's files: tests, saved plans and kite.yaml.
package spec

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Error is a mistake in a test, plan or config file.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func Errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Test is one test case, in the Autosana-compatible format plus Kite's optional fields.
type Test struct {
	Key           string
	Name          string
	Labels        []string
	Priority      Priority
	Timeout       time.Duration
	SetupHooks    []HookCall
	TeardownHooks []HookCall
	Instructions  string
	Checks        []Check
	// Source is the file the test came from, or "".
	Source string
}

type Priority int

const (
	High Priority = iota
	Normal
	Low
)

const DefaultTimeout = 5 * time.Minute

func (t *Test) HasLabel(label string) bool {
	return slices.ContainsFunc(t.Labels, func(l string) bool { return strings.EqualFold(l, label) })
}

// RunsOn: a test's platforms are its android and ios labels; one with neither runs on both.
func (t *Test) RunsOn(platform string) bool {
	return t.HasLabel(platform) || !t.HasLabel("android") && !t.HasLabel("ios")
}

// Field is one entry of a YAML map, kept in file order.
type Field struct {
	Name  string
	Value any
}

type Fields []Field

func (f *Fields) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: expected a map", n.Line)
	}
	for i := 0; i < len(n.Content); i += 2 {
		var value any
		if err := n.Content[i+1].Decode(&value); err != nil {
			return err
		}
		*f = append(*f, Field{n.Content[i].Value, value})
	}
	return nil
}

// HookCall is a named hook with optional parameters: `- create-user` or `- topup-balance: {amount: 500}`.
type HookCall struct {
	Name   string
	Params Fields
}

func (h *HookCall) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		h.Name = n.Value
		return nil
	}
	if n.Kind != yaml.MappingNode || len(n.Content) != 2 {
		return fmt.Errorf("line %d: a hook entry must have exactly one name", n.Line)
	}
	h.Name = n.Content[0].Value
	if n.Content[1].Kind != yaml.MappingNode {
		return nil
	}
	return n.Content[1].Decode(&h.Params)
}

// Check is a backend check: run Hook, then compare its JSON output against Expect.
type Check struct {
	Hook   string `yaml:"hook"`
	Params Fields `yaml:"params"`
	Expect Fields `yaml:"expect"`
}

// list accepts a single value where a list is expected.
type list[T any] []T

func (l *list[T]) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		return n.Decode((*[]T)(l))
	}
	var one T
	if err := n.Decode(&one); err != nil {
		return err
	}
	*l = list[T]{one}
	return nil
}

// LoadAll reads every test under dir. Plan files (*.plan.yaml) are skipped.
func LoadAll(dir string) ([]*Test, error) {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, Errorf("Tests folder not found: %s", dir)
	}
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		ext := filepath.Ext(path)
		if err == nil && !d.IsDir() && (ext == ".yaml" || ext == ".yml") && !strings.Contains(d.Name(), ".plan.") {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(files)
	var tests []*Test
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		test, err := Parse(string(text), file)
		if err != nil {
			return nil, err
		}
		tests = append(tests, test)
	}
	return tests, nil
}

// Parse reads one test. source is its file, or "" for text that has none.
func Parse(text, source string) (*Test, error) {
	where := source
	if where == "" {
		where = "<inline>"
	}
	var raw struct {
		Key           string         `yaml:"key"`
		Name          string         `yaml:"name"`
		Labels        list[string]   `yaml:"labels"`
		Priority      string         `yaml:"priority"`
		Timeout       string         `yaml:"timeout"`
		SetupHooks    list[HookCall] `yaml:"setup_hooks"`
		TeardownHooks list[HookCall] `yaml:"teardown_hooks"`
		Instructions  string         `yaml:"instructions"`
		Checks        list[Check]    `yaml:"checks"`
	}
	if err := decode([]byte(text), &raw, where); err != nil {
		return nil, err
	}
	t := &Test{
		Key: raw.Key, Name: raw.Name, Labels: raw.Labels, Priority: Normal, Timeout: DefaultTimeout, SetupHooks: raw.SetupHooks,
		TeardownHooks: raw.TeardownHooks, Instructions: strings.TrimSpace(raw.Instructions), Checks: raw.Checks, Source: source,
	}
	if t.Key == "" {
		return nil, Errorf("%s: 'key' is required", where)
	}
	if t.Instructions == "" {
		return nil, Errorf("%s: 'instructions' is required", where)
	}
	if t.Name == "" {
		t.Name = t.Key
	}
	switch strings.ToLower(raw.Priority) {
	case "high":
		t.Priority = High
	case "", "normal":
	case "low":
		t.Priority = Low
	default:
		return nil, Errorf("%s: priority must be high, normal or low, not '%s'", where, raw.Priority)
	}
	if raw.Timeout != "" {
		timeout, err := parseDuration(raw.Timeout)
		if err != nil {
			return nil, Errorf("%s: %v", where, err)
		}
		t.Timeout = timeout
	}
	for _, c := range t.Checks {
		if c.Hook == "" {
			return nil, Errorf("%s: a check needs a 'hook'", where)
		}
		if c.Expect == nil {
			return nil, Errorf("%s: check '%s' needs an 'expect' map", where, c.Hook)
		}
	}
	return t, nil
}

var duration = regexp.MustCompile(`^(\d+)\s*(ms|s|m|h)?$`)

// parseDuration reads "300ms", "30s", "5m", "1h" or a bare number of seconds.
func parseDuration(value string) (time.Duration, error) {
	m := duration.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return 0, fmt.Errorf("invalid duration '%s' (use e.g. 30s, 5m)", value)
	}
	n, err := strconv.Atoi(m[1])
	unit := map[string]time.Duration{"ms": time.Millisecond, "": time.Second, "s": time.Second, "m": time.Minute, "h": time.Hour}[m[2]]
	return time.Duration(n) * unit, err
}

func decode(text []byte, into any, where string) error {
	if err := yaml.Unmarshal(text, into); err != nil {
		return Errorf("%s: invalid YAML (%s)", where, strings.ReplaceAll(strings.TrimPrefix(err.Error(), "yaml: "), "\n", " "))
	}
	return nil
}
