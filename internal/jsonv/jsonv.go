// Package jsonv reads JSON whose shape is not guaranteed (model replies, tool output) without failing on missing fields.
package jsonv

import (
	"encoding/json"
	"strconv"
	"strings"
)

// V is one JSON value. The zero V is a missing value: every getter on it returns its default.
type V struct {
	v  any
	ok bool
}

// Parse reads the first JSON value in s and ignores anything after it.
func Parse(s string) (V, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return V{}, err
	}
	return V{x, true}, nil
}

// Get walks object keys and array indexes.
func (v V) Get(path ...string) V {
	for _, key := range path {
		switch x := v.v.(type) {
		case map[string]any:
			child, ok := x[key]
			v = V{child, ok}
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return V{}
			}
			v = V{x[i], true}
		default:
			return V{}
		}
	}
	return v
}

func (v V) Exists() bool { return v.ok }
func (v V) IsNull() bool { return v.v == nil }

// Str is the value when it is a JSON string.
func (v V) Str() (string, bool) { s, ok := v.v.(string); return s, ok }

// Text is a scalar as text, or def when it is missing, null, an object or an array.
func (v V) Text(def string) string {
	switch x := v.v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	}
	return def
}

func (v V) IsNumber() bool { _, ok := v.v.(json.Number); return ok }

// Float accepts numbers and numeric strings, which models send now and then.
func (v V) Float(def float64) float64 {
	if f, err := strconv.ParseFloat(strings.TrimSpace(v.Text("")), 64); err == nil {
		return f
	}
	return def
}

func (v V) Bool(def bool) bool {
	switch v.Text("") {
	case "true":
		return true
	case "false":
		return false
	}
	return def
}

func (v V) IsBool() bool { _, ok := v.v.(bool); return ok }

func (v V) IsArray() bool { _, ok := v.v.([]any); return ok }

func (v V) Items() []V {
	list, _ := v.v.([]any)
	items := make([]V, len(list))
	for i, x := range list {
		items[i] = V{x, true}
	}
	return items
}

// Object is the value's fields, or nil when it is not an object.
func (v V) Object() map[string]any { m, _ := v.v.(map[string]any); return m }

func (v V) String() string { b, _ := json.Marshal(v.v); return string(b) }
