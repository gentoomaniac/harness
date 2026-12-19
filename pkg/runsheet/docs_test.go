package runsheet

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/expect"
)

// TestRunsheetDocNamesEveryFieldAndKind keeps docs/runsheet.md in step with the types: a new
// field or kind that is not documented fails here.
func TestRunsheetDocNamesEveryFieldAndKind(t *testing.T) {
	content, err := os.ReadFile("../../docs/runsheet.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(content)

	for _, structType := range []reflect.Type{
		reflect.TypeFor[Sheet](), reflect.TypeFor[ReportOptions](), reflect.TypeFor[Step](),
		reflect.TypeFor[CommandCheck](), reflect.TypeFor[expect.Expect](), reflect.TypeFor[expect.FileCheck](),
	} {
		for i := range structType.NumField() {
			field := structType.Field(i)
			if !field.IsExported() {
				continue
			}
			if name := yamlName(field); !strings.Contains(doc, "`"+name+"`") {
				t.Errorf("docs/runsheet.md does not mention %s.%s as `%s`", structType.Name(), field.Name, name)
			}
		}
	}
	for kind := range kindFields {
		if !strings.Contains(doc, "### `"+string(kind)+"`") {
			t.Errorf("docs/runsheet.md has no section for kind %s", kind)
		}
	}
	for _, failureType := range FailureTypes {
		if !strings.Contains(doc, "`"+failureType+"`") {
			t.Errorf("docs/runsheet.md does not list failure type %s", failureType)
		}
	}
}
