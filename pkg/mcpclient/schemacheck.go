package mcpclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
)

// maxSchemaSteps is the most subschemas one value may be checked against at the same level
// of the instance (references, allOf, ...), counted along every path. The validator has no
// limit of its own, so a schema of a few bytes that fans out (each definition refers to the
// next twice) would take longer than any timeout.
const maxSchemaSteps = 4096

// Keywords whose subschemas apply to the same value as the schema itself, and those whose
// subschemas apply to a part of it. A reference cycle through the first kind never consumes
// input and recurses without end; through the second it ends with the input. "Named" ones
// hold a map of names to schemas, the others a schema or a list of schemas.
var (
	sameInstanceKeywords      = []string{"allOf", "anyOf", "oneOf", "not", "if", "then", "else"}
	sameInstanceNamedKeywords = []string{"dependentSchemas", "dependencies"}
	partKeywords              = []string{"additionalProperties", "items", "prefixItems", "additionalItems", "contains", "propertyNames", "unevaluatedItems", "unevaluatedProperties"}
	partNamedKeywords         = []string{"properties", "patternProperties"}
)

// unsafeSchema says why validating arguments against the schema (JSON) could recurse without
// end or take too many steps, or "" if it cannot. Only references into the schema itself
// ("#" and "#/pointer") are understood; $dynamicRef and $id, which would change what a
// reference means, are refused, as they cannot be checked here.
func unsafeSchema(schemaJSON []byte) string {
	var root any
	if err := json.Unmarshal(schemaJSON, &root); err != nil {
		return "its input schema is not JSON"
	}
	walk := &schemaWalk{root: root, steps: map[uintptr]int{}, started: map[uintptr]bool{}}
	steps, err := walk.count(root, map[uintptr]bool{})
	switch {
	case err != nil:
		return err.Error()
	case steps > maxSchemaSteps:
		return fmt.Sprintf("its input schema makes a value be checked against more than %d subschemas", maxSchemaSteps)
	}
	return ""
}

type schemaWalk struct {
	root any
	// steps memoizes the count of a finished subschema; started marks one being counted, so
	// that a cycle that does consume input (through properties, items) is entered once.
	steps   map[uintptr]int
	started map[uintptr]bool
}

// count returns how many subschemas a value is checked against at this level when it meets
// schema, or an error for a reference cycle that consumes no input. chain holds the schemas
// being applied to the same value.
func (w *schemaWalk) count(schema any, chain map[uintptr]bool) (int, error) {
	node, ok := schema.(map[string]any)
	if !ok {
		return 1, nil
	}
	id := reflect.ValueOf(node).Pointer()
	if chain[id] {
		return 0, errors.New("its input schema has a reference cycle that consumes no input")
	}
	if steps, done := w.steps[id]; done {
		return steps, nil
	}
	if w.started[id] {
		return 0, nil
	}
	for _, keyword := range []string{"$dynamicRef", "$id"} {
		if _, ok := node[keyword]; ok {
			return 0, fmt.Errorf("its input schema uses %s, which is not supported", keyword)
		}
	}
	w.started[id] = true
	chain[id] = true
	defer delete(chain, id)

	var same []any
	if ref, ok := node["$ref"].(string); ok {
		target, err := w.follow(ref)
		if err != nil {
			return 0, err
		}
		same = append(same, target)
	}
	for _, keyword := range sameInstanceKeywords {
		same = append(same, subschemas(node[keyword])...)
	}
	for _, keyword := range sameInstanceNamedKeywords {
		same = append(same, namedSubschemas(node[keyword])...)
	}
	steps := 1
	for _, child := range same {
		n, err := w.count(child, chain)
		if err != nil {
			return 0, err
		}
		steps = min(steps+n, maxSchemaSteps+1)
	}

	var part []any
	for _, keyword := range partKeywords {
		part = append(part, subschemas(node[keyword])...)
	}
	for _, keyword := range partNamedKeywords {
		part = append(part, namedSubschemas(node[keyword])...)
	}
	for _, child := range part {
		if _, err := w.count(child, map[uintptr]bool{}); err != nil {
			return 0, err
		}
	}
	w.steps[id] = steps
	return steps, nil
}

// subschemas lists what a keyword holds that is one schema or a list of them.
func subschemas(value any) []any {
	switch v := value.(type) {
	case map[string]any:
		return []any{v}
	case []any:
		return v
	}
	return nil
}

// namedSubschemas lists the values of a keyword that holds a map of names to schemas.
func namedSubschemas(value any) []any {
	named, _ := value.(map[string]any)
	schemas := make([]any, 0, len(named))
	for _, schema := range named {
		schemas = append(schemas, schema)
	}
	return schemas
}

// follow returns the part of the schema a local reference ("#" or "#/a/b") points to.
func (w *schemaWalk) follow(ref string) (any, error) {
	if ref == "#" {
		return w.root, nil
	}
	pointer, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("its input schema has the reference %q; only references into the schema itself (#/...) are supported", ref)
	}
	current := w.root
	for _, part := range strings.Split(pointer, "/") {
		part, err := url.PathUnescape(part)
		if err != nil {
			return nil, fmt.Errorf("its input schema has the unreadable reference %q", ref)
		}
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch container := current.(type) {
		case map[string]any:
			current = container[part]
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(container) {
				return nil, fmt.Errorf("its input schema has the reference %q, which points nowhere", ref)
			}
			current = container[index]
		default:
			return nil, fmt.Errorf("its input schema has the reference %q, which points nowhere", ref)
		}
	}
	if current == nil {
		return nil, fmt.Errorf("its input schema has the reference %q, which points nowhere", ref)
	}
	return current, nil
}
