package mcpclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/gentoomaniac/harness/pkg/capout"
)

// The walk of checkArguments is bounded by what it visits, not by a model of the schema: it
// stops at maxCheckDepth levels or maxCheckVisits pairs of a schema node and a value.
const (
	maxCheckDepth  = 32
	maxCheckVisits = 10_000
)

// errCheckBound says the walk stopped at one of its bounds. It is no mismatch.
var errCheckBound = errors.New("the check reached its bounds")

// checkArguments checks call arguments against a tool's input schema, which came from the
// server, as plain decoded JSON. It knows only `type`, `properties`, `required`, `items` (one
// schema), `enum` and `additionalProperties: false`, with keys matched exactly. Everything else,
// above all `$ref` and the combinators, is ignored and never resolved: the server validates its
// own input with the full language, and this check only gives the model a clear error early.
//
// The schema is untrusted, so the walk is bounded. At a bound it fails open: the arguments are
// passed on, because a server that cannot handle them says so itself, while failing closed would
// refuse a legitimate call whose arguments are merely large.
func checkArguments(schema, arguments map[string]any) error {
	walk := argumentWalk{}
	err := walk.check(schema, arguments, "arguments", 0)
	if errors.Is(err, errCheckBound) {
		return nil
	}
	return err
}

type argumentWalk struct {
	visits int
}

// check compares one value with one schema node; where names the value for the error.
func (w *argumentWalk) check(node any, value any, where string, depth int) error {
	schema, ok := node.(map[string]any)
	if !ok {
		return nil // true, false and anything else that is not an object constrains nothing here
	}
	w.visits++
	if depth > maxCheckDepth || w.visits > maxCheckVisits {
		return errCheckBound
	}
	if err := checkType(schema["type"], value, where); err != nil {
		return err
	}
	if enum, ok := schema["enum"].([]any); ok && !slices.ContainsFunc(enum, func(allowed any) bool { return reflect.DeepEqual(allowed, value) }) {
		allowed, _ := json.Marshal(enum)
		return fmt.Errorf("%s must be one of %s", where, capout.OneLine(string(allowed), 200))
	}
	switch typed := value.(type) {
	case map[string]any:
		return w.checkObject(schema, typed, where, depth)
	case []any:
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return nil
		}
		for i, element := range typed {
			if err := w.check(items, element, fmt.Sprintf("%s[%d]", where, i), depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *argumentWalk) checkObject(schema map[string]any, object map[string]any, where string, depth int) error {
	required, _ := schema["required"].([]any)
	for _, entry := range required {
		if name, ok := entry.(string); ok {
			if _, present := object[name]; !present {
				return fmt.Errorf("%s is missing the required property %q", where, name)
			}
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	// patternProperties is not checked, so a closed object that has it may admit names this
	// check cannot see: then no name is refused for being unlisted.
	_, patterns := schema["patternProperties"]
	closed := schema["additionalProperties"] == false && !patterns
	// Sorted, so the same arguments always get the same error.
	names := make([]string, 0, len(object))
	for name := range object {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		property, known := properties[name]
		if !known && closed {
			return fmt.Errorf("%s has the property %q, which the schema does not list", where, name)
		}
		if err := w.check(property, object[name], where+"."+name, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// checkType checks a `type` keyword, a name or a list of names. A name it does not know matches.
func checkType(types any, value any, where string) error {
	var names []string
	switch typed := types.(type) {
	case string:
		names = []string{typed}
	case []any:
		for _, entry := range typed {
			if name, ok := entry.(string); ok {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	for _, name := range names {
		if hasJSONType(name, value) {
			return nil
		}
	}
	return fmt.Errorf("%s must be %s, not %s", where, strings.Join(names, " or "), jsonTypeOf(value))
}

func hasJSONType(name string, value any) bool {
	switch name {
	case "integer":
		number, ok := value.(float64)
		return ok && number == math.Trunc(number)
	case "number", "string", "boolean", "object", "array", "null":
		return jsonTypeOf(value) == name
	}
	return true
}

func jsonTypeOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}
