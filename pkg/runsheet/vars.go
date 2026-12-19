package runsheet

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Expand replaces ${name} in text. A name is looked up in captured first, then in vars. Values
// from vars are inserted as written (the sheet's author may mean them as regex); captured values
// come from program output, so inRegex makes them match literally (regexp.QuoteMeta).
// `$$` stands for a literal `$`; any other `$` (a regex end anchor, say) stays as it is. An
// unknown name is an error, never an empty string.
func Expand(text string, vars, captured map[string]string, inRegex bool) (string, error) {
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '$' || i+1 == len(text) {
			out.WriteByte(text[i])
			continue
		}
		switch text[i+1] {
		case '$':
			out.WriteByte('$')
			i++
		case '{':
			end := strings.IndexByte(text[i:], '}')
			if end < 0 {
				return "", fmt.Errorf("unterminated ${ in %q", text)
			}
			name := text[i+2 : i+end]
			if !variableName.MatchString(name) {
				return "", fmt.Errorf("invalid variable name ${%s}", name)
			}
			value, isCaptured := captured[name]
			if isCaptured && inRegex {
				value = regexp.QuoteMeta(value)
			}
			if !isCaptured {
				var ok bool
				if value, ok = vars[name]; !ok {
					return "", fmt.Errorf("unknown variable ${%s}", name)
				}
			}
			out.WriteString(value)
			i += end
		default:
			out.WriteByte('$')
		}
	}
	return out.String(), nil
}

// Resolve returns a copy of the step with every ${name} replaced, and its regexes compiled. The
// engine calls it when it reaches the step, with Sheet.Vars and what earlier steps captured.
// Fields tagged `regex:"true"` get captured values quoted (see Expand). Errors name the field
// they come from.
func (s Step) Resolve(vars, captured map[string]string) (Step, error) {
	expanded, err := mapStrings(reflect.ValueOf(s), "", false, func(text string, inRegex bool) (string, error) {
		return Expand(text, vars, captured, inRegex)
	})
	if err != nil {
		return Step{}, err
	}
	step := expanded.Interface().(Step)
	if err := step.compile(); err != nil {
		return Step{}, err
	}
	return step, nil
}

// mapStrings returns a deep copy of v with fn applied to every string, so a resolved step shares
// nothing with the sheet's original. path names the field for error messages; inRegex tells fn
// that the string sits in a field tagged `regex:"true"`, or below one.
func mapStrings(v reflect.Value, path string, inRegex bool, fn func(string, bool) (string, error)) (reflect.Value, error) {
	wrap := func(err error) error {
		if path == "" {
			return err
		}
		return fmt.Errorf("%s: %w", path, err)
	}

	switch v.Kind() {
	case reflect.String:
		text, err := fn(v.String(), inRegex)
		if err != nil {
			return v, wrap(err)
		}
		out := reflect.New(v.Type()).Elem()
		out.SetString(text)
		return out, nil

	case reflect.Slice:
		if v.IsNil() {
			return v, nil
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			item, err := mapStrings(v.Index(i), fmt.Sprintf("%s[%d]", path, i), inRegex, fn)
			if err != nil {
				return v, err
			}
			out.Index(i).Set(item)
		}
		return out, nil

	case reflect.Map:
		if v.IsNil() {
			return v, nil
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for iter := v.MapRange(); iter.Next(); {
			item, err := mapStrings(iter.Value(), fmt.Sprintf("%s[%v]", path, iter.Key()), inRegex, fn)
			if err != nil {
				return v, err
			}
			out.SetMapIndex(iter.Key(), item)
		}
		return out, nil

	case reflect.Pointer:
		if v.IsNil() {
			return v, nil
		}
		item, err := mapStrings(v.Elem(), path, inRegex, fn)
		if err != nil {
			return v, err
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(item)
		return out, nil

	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v) // copies the unexported fields, which hold only derived data
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			item, err := mapStrings(v.Field(i), joinPath(path, yamlName(field)), inRegex || field.Tag.Get("regex") == "true", fn)
			if err != nil {
				return v, err
			}
			out.Field(i).Set(item)
		}
		return out, nil

	default:
		return v, nil
	}
}

func joinPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// yamlName is the field's name as it is written in a run sheet.
func yamlName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
	if name == "" {
		return strings.ToLower(field.Name)
	}
	return name
}
