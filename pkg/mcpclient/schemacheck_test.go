package mcpclient

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestUnsafeSchema(t *testing.T) {
	// Each definition refers to the next twice: 2^20 checks of one value.
	var fanOut strings.Builder
	fanOut.WriteString(`{"$ref":"#/$defs/d0","$defs":{`)
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&fanOut, `"d%d":{"allOf":[{"$ref":"#/$defs/d%d"},{"$ref":"#/$defs/d%d"}]},`, i, i+1, i+1)
	}
	fanOut.WriteString(`"d20":{"type":"string"}}}`)

	tests := []struct {
		name, schema, want string
	}{
		{"plain", `{"type":"object","properties":{"a":{"type":"string"}}}`, ""},
		{"a tree that refers to itself through properties", `{"type":"object","properties":{"child":{"$ref":"#"}}}`, ""},
		{"a list of itself", `{"$defs":{"node":{"properties":{"kids":{"items":{"$ref":"#/$defs/node"}}}}},"$ref":"#/$defs/node"}`, ""},
		{"a reference to itself", `{"$ref":"#"}`, "consumes no input"},
		{"a cycle through allOf", `{"$defs":{"a":{"allOf":[{"$ref":"#/$defs/b"}]},"b":{"anyOf":[{"$ref":"#/$defs/a"}]}},"$ref":"#/$defs/a"}`, "consumes no input"},
		{"a cycle hidden below properties", `{"properties":{"x":{"$ref":"#/properties/x"}}}`, "consumes no input"},
		{"a fan out", fanOut.String(), "more than"},
		{"a reference outside the schema", `{"$ref":"https://example.com/s.json"}`, "only references into"},
		{"a reference to nowhere", `{"$ref":"#/$defs/missing"}`, "points nowhere"},
		{"a dynamic reference", `{"$dynamicRef":"#x"}`, "$dynamicRef"},
		{"an id", `{"$id":"https://example.com/s","$ref":"#"}`, "$id"},
		{"not json", `{`, "not JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := unsafeSchema([]byte(tt.schema))
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Errorf("unsafeSchema = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCatalogLeavesOutAToolWithACyclingSchema(t *testing.T) {
	manager := catalogManager(t, 1, 1000, &mcp.Tool{Name: "loop", InputSchema: map[string]any{"type": "object", "$ref": "#"}})
	offered, problems := manager.Tools(context.Background(), []string{"docs.t000", "docs.loop"})
	if len(offered) != 1 || !strings.Contains(strings.Join(problems, "\n"), "consumes no input") {
		t.Errorf("offered %d, problems %v", len(offered), problems)
	}
}
