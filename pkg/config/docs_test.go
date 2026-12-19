package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// TestConfigDocNamesEveryKey keeps docs/config.md in step with Config: every key must appear as
// `section.key` (`mcp.servers.name` for the keys of a server).
func TestConfigDocNamesEveryKey(t *testing.T) {
	content, err := os.ReadFile("../../docs/config.md")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	collectKeys(reflect.TypeFor[Config](), "", &keys)
	if len(keys) < 20 {
		t.Fatalf("found only %d keys: %v", len(keys), keys)
	}
	for _, key := range keys {
		if !strings.Contains(string(content), "`"+key+"`") {
			t.Errorf("docs/config.md does not mention `%s`", key)
		}
	}
}

// collectKeys appends the dotted TOML name of every key below structType, descending into
// structs and slices of structs.
func collectKeys(structType reflect.Type, prefix string, keys *[]string) {
	for i := range structType.NumField() {
		field := structType.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if name == "" || name == "-" {
			continue
		}
		path := prefix + name
		element := field.Type
		if element.Kind() == reflect.Slice {
			element = element.Elem()
		}
		if element.Kind() == reflect.Struct {
			collectKeys(element, path+".", keys)
			continue
		}
		*keys = append(*keys, path)
	}
}
