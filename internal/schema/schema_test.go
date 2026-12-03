package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateSchema(t *testing.T) {
	s := json.RawMessage(`{"type":"object","properties":{"port":{"type":"integer"},"name":{"type":"string"}},"additionalProperties":false}`)
	if err := Validate(s, map[string]any{"port": 80}); err != nil {
		t.Errorf("valid value: %v", err)
	}
	err := Validate(s, map[string]any{"port": "x", "other": 1})
	if err == nil || !strings.Contains(err.Error(), "/port") || !strings.Contains(err.Error(), "other") {
		t.Errorf("err = %v, want both violations", err)
	}
	if err := Validate(nil, 1); err != nil {
		t.Errorf("nil schema: %v", err)
	}
	if err := Validate(json.RawMessage(`{`), 1); err == nil {
		t.Error("broken schema accepted")
	}
}
