package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"version"}, strings.NewReader(""), &out, &errb)
	if code != 0 || out.String() != "onedeploy dev\nmodule protocol 1\n" || errb.Len() != 0 {
		t.Errorf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestUnknownCommandIsUsageError(t *testing.T) {
	var out, errb bytes.Buffer
	code := Execute([]string{"nope"}, strings.NewReader(""), &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "unknown command") || !strings.Contains(errb.String(), "Usage:") {
		t.Errorf("code=%d err=%q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout=%q", out.String())
	}
}
