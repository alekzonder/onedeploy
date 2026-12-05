package configfile

import (
	"reflect"
	"strings"
)

// Keys lists the keys of a configuration file whose raw form is the
// struct v, by their yaml tags, as dotted paths: a nested struct adds its
// keys under its own (log.level), a map of structs adds them under a
// placeholder named after the map's key without its plural s
// (products.<product>.registry.description), a list of structs under "[]"
// (serves[].product). A struct without yaml tags (one that reads itself),
// a map of scalars or of anything and a list of scalars is one key. The
// configuration page's test uses it to find keys the page lacks.
func Keys(v any) []string {
	var out []string
	walkKeys(reflect.TypeOf(v), "", &out)
	return out
}

func walkKeys(t reflect.Type, prefix string, out *[]string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	tagged := false
	if t.Kind() == reflect.Struct {
		for i := range t.NumField() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			if name == "" || name == "-" {
				continue
			}
			tagged = true
			walkKeys(t.Field(i).Type, join(prefix, name), out)
		}
	}
	if tagged {
		return
	}
	switch {
	case t.Kind() == reflect.Map && isStruct(t.Elem()):
		last := prefix[strings.LastIndex(prefix, ".")+1:]
		walkKeys(t.Elem(), join(prefix, "<"+strings.TrimSuffix(last, "s")+">"), out)
	case t.Kind() == reflect.Slice && isStruct(t.Elem()):
		walkKeys(t.Elem(), prefix+"[]", out)
	default:
		*out = append(*out, prefix)
	}
}

func isStruct(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct
}

func join(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}
