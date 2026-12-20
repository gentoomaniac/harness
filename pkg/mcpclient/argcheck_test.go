package mcpclient

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestCheckArgumentsGivesClearErrors(t *testing.T) {
	schema := `{"type":"object","required":["name"],"additionalProperties":false,"properties":{
		"name":{"type":"string"},
		"mode":{"enum":["fast","slow"]},
		"count":{"type":"integer"},
		"tags":{"type":"array","items":{"type":["string","null"]}},
		"nested":{"type":"object","required":["id"],"properties":{"id":{"type":"number"}}}}}`
	tests := []struct {
		name, arguments, want string // want "" means the arguments fit
	}{
		{"fits", `{"name":"a","mode":"fast","count":3,"tags":["x",null],"nested":{"id":1.5}}`, ""},
		{"required missing", `{"mode":"fast"}`, `missing the required property "name"`},
		{"wrong type", `{"name":3}`, "arguments.name must be string, not number"},
		{"not an integer", `{"name":"a","count":1.5}`, "arguments.count must be integer"},
		{"not in the enum", `{"name":"a","mode":"medium"}`, `must be one of ["fast","slow"]`},
		{"wrong item", `{"name":"a","tags":["x",1]}`, "arguments.tags[1] must be string or null, not number"},
		{"nested object", `{"name":"a","nested":{}}`, `arguments.nested is missing the required property "id"`},
		{"nested type", `{"name":"a","nested":{"id":"x"}}`, "arguments.nested.id must be number"},
		{"closed object", `{"name":"a","extra":1}`, `has the property "extra"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkArguments(decode(t, schema), decode(t, tt.arguments))
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// patternProperties is not checked, so a closed object with it does not refuse names it does not
// list: they may be ones the patterns admit.
func TestClosedObjectWithPatternPropertiesAdmitsUnlistedNames(t *testing.T) {
	schema := `{"type":"object","additionalProperties":false,"properties":{"name":{"type":"string"}},
		"patternProperties":{"^x-":{"type":"string"}}}`
	if err := checkArguments(decode(t, schema), decode(t, `{"name":"a","x-extra":"b"}`)); err != nil {
		t.Errorf("error = %v", err)
	}
	if err := checkArguments(decode(t, schema), decode(t, `{"name":3}`)); err == nil {
		t.Error("a listed property of the wrong type passed")
	}
}

// What the old validator choked on is plain data here: only the keywords above count, matched
// exactly, and nothing is resolved.
func TestCheckArgumentsIgnoresWhatItDoesNotKnow(t *testing.T) {
	var fanOut strings.Builder
	fanOut.WriteString(`{"$defs":{`)
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&fanOut, `"d%d":{"allOf":[{"$ref":"#/$defs/d%d"},{"$ref":"#/$defs/d%d"}]},`, i, i+1, i+1)
	}
	fanOut.WriteString(`"d16":{"type":"string"}},"properties":{"a":{"$ref":"#/$defs/d0"}},"items":{"$ref":"#/$defs/d0"}}`)
	schemas := map[string]string{
		"keyword case variants": `{"$REF":"#","AllOf":[{"$ref":"#"}],"Properties":{"a":{"type":"string"}},"TYPE":"string"}`,
		"an encoded reference":  `{"$ref":"#/$defs/a%2Fb","$defs":{"a/b":{"$ref":"#"}}}`,
		"a fan out":             fanOut.String(),
		"a reference to itself": `{"$ref":"#","properties":{"a":{"$ref":"#/properties/a"}}}`,
	}
	for name, schema := range schemas {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- checkArguments(decode(t, schema), decode(t, `{"a":"x"}`)) }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("error = %v, want none", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the check did not finish")
			}
		})
	}
}

func TestCheckArgumentsIsBounded(t *testing.T) {
	// 9000 is as deep as the JSON decoder (10 000) lets either side go.
	const levels = 9000
	deepSchema := `{"properties":{"a":` + strings.Repeat(`{"items":`, levels) + `{"type":"string"}` + strings.Repeat(`}`, levels) + `}}`
	deepArguments := `{"a":` + strings.Repeat(`[`, levels) + `1` + strings.Repeat(`]`, levels) + `}`
	if err := checkArguments(decode(t, deepSchema), decode(t, deepArguments)); err != nil {
		t.Errorf("error = %v; at the bound the arguments must be passed on", err)
	}
	// A mismatch above the bound is still found.
	if err := checkArguments(decode(t, `{"type":"string"}`), decode(t, deepArguments)); err == nil {
		t.Error("a wrong type at the top went unnoticed")
	}
	// A wide array ends at the visit bound: the wrong element after it is not seen.
	elements := make([]string, maxCheckVisits+10)
	for i := range elements {
		elements[i] = `"x"`
	}
	elements[len(elements)-1] = `1`
	schema := decode(t, `{"properties":{"list":{"items":{"type":"string"}}}}`)
	arguments := decode(t, `{"list":[`+strings.Join(elements, ",")+`]}`)
	if err := checkArguments(schema, arguments); err != nil {
		t.Errorf("error = %v, want none past the visit bound", err)
	}
}

func TestCatalogLeavesOutASchemaThatIsNotAnObjectType(t *testing.T) {
	tests := []struct{ schema, want string }{
		{`"string"`, "not a JSON object"},
		{`{"type":"array"}`, "does not describe an object"},
		{`{"type":["object","null"]}`, "does not describe an object"},
		{`{"type":"object"}`, ""},
		{`{"properties":{}}`, ""},
	}
	for _, tt := range tests {
		var schema any
		if err := json.Unmarshal([]byte(tt.schema), &schema); err != nil {
			t.Fatal(err)
		}
		got := catalogProblem(&mcp.Tool{Name: "x", InputSchema: schema})
		if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
			t.Errorf("catalogProblem(%s) = %q, want %q", tt.schema, got, tt.want)
		}
	}
}
