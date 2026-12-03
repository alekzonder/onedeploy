// Package schema validates params against the JSON Schema a module publishes.
package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// Validate checks value against schemaJSON. A nil or null schema accepts
// everything. The error lists every violation with its path; it never quotes
// a value, because values may be secrets.
func Validate(schemaJSON json.RawMessage, value any) error {
	trimmed := bytes.TrimSpace(schemaJSON)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(trimmed))
	if err != nil {
		return fmt.Errorf("invalid params schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("params.json", doc); err != nil {
		return fmt.Errorf("invalid params schema: %w", err)
	}
	s, err := c.Compile("params.json")
	if err != nil {
		return fmt.Errorf("invalid params schema: %w", err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	err = s.Validate(inst)
	if err == nil {
		return nil
	}
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return errors.New("invalid params: they do not match the schema")
	}
	var msgs []string
	collect(verr, &msgs)
	sort.Strings(msgs)
	return fmt.Errorf("invalid params: %s", strings.Join(msgs, "; "))
}

func collect(e *jsonschema.ValidationError, out *[]string) {
	if len(e.Causes) == 0 {
		loc := "/" + strings.Join(e.InstanceLocation, "/")
		*out = append(*out, loc+": "+leafMessage(e))
		return
	}
	for _, cause := range e.Causes {
		collect(cause, out)
	}
}

// leafMessage describes a violation by the schema keyword, not by the value.
func leafMessage(e *jsonschema.ValidationError) string {
	switch x := e.ErrorKind.(type) {
	case *kind.Required:
		return "missing " + strings.Join(x.Missing, ", ")
	case *kind.AdditionalProperties:
		return "unknown key " + strings.Join(x.Properties, ", ")
	case *kind.Type:
		return fmt.Sprintf("must be %s, got %s", strings.Join(x.Want, " or "), x.Got)
	}
	path := e.ErrorKind.KeywordPath()
	if len(path) == 0 {
		return "does not match the schema"
	}
	return "violates " + strings.Join(path, "/")
}
