package spec

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Variables are values produced by setup hooks (e.g. phone_number) and used as {{name}} in instructions and plans.
type Variables map[string]string

var variable = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*}}`)

// Interpolate replaces every {{name}}. An unknown name is an error, so a typo never reaches the app as literal text.
func (v Variables) Interpolate(text string) (string, error) {
	var err error
	out := variable.ReplaceAllStringFunc(text, func(m string) string {
		name := variable.FindStringSubmatch(m)[1]
		value, ok := v[name]
		if !ok && err == nil {
			err = Errorf("Unknown variable {{%s}}. Known: %s", name, Names(v))
		}
		return value
	})
	return out, err
}

func VariablesIn(text string) []string {
	var names []string
	for _, m := range variable.FindAllStringSubmatch(text, -1) {
		names = append(names, m[1])
	}
	return names
}

// Names lists a map's keys for a message: [a, b].
func Names[V any, M ~map[string]V](m M) string {
	return "[" + strings.Join(slices.Sorted(maps.Keys(m)), ", ") + "]"
}
