package configfile

import (
	"strings"
	"testing"
	"time"
)

func TestDecodeWrongKind(t *testing.T) {
	type raw struct {
		List  []string          `yaml:"list"`
		Map   map[string]string `yaml:"map"`
		Inner struct {
			X string `yaml:"x"`
		} `yaml:"inner"`
		Word string `yaml:"word"`
	}
	for _, tc := range []struct{ doc, want string }{
		{"list: a\n", "line 1: wrong kind of value: a list is expected"},
		{"map: [a]\n", "line 1: wrong kind of value: a mapping is expected"},
		{"inner: a\n", "line 1: wrong kind of value: a mapping is expected"},
		{"word: [a]\n", "line 1: wrong kind of value: a scalar is expected"},
		{"other: 1\n", `line 1: unknown key "other"`},
		{"", "the file is empty"},
		{"word: a\n---\nword: b\n", "the file holds more than one YAML document"},
	} {
		var r raw
		err := Decode([]byte(tc.doc), &r)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%q: %v, want %q", tc.doc, err, tc.want)
		}
	}
}

func TestDuration(t *testing.T) {
	for _, tc := range []struct {
		text string
		want time.Duration
		err  string
	}{
		{"", time.Minute, ""},
		{"90s", 90 * time.Second, ""},
		{"soon", 0, `wait "soon": must be a duration such as 30s or 15m`},
		{"0s", 0, `wait "0s": must be positive`},
		{"-1m", 0, `wait "-1m": must be positive`},
	} {
		got, err := Duration("wait", tc.text, time.Minute)
		if tc.err == "" && (err != nil || got != tc.want) {
			t.Errorf("%q: %v %v", tc.text, got, err)
		}
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%q: %v", tc.text, err)
		}
	}
}

func TestAbsAndDefaults(t *testing.T) {
	if Abs("/etc", "x") != "/etc/x" || Abs("/etc", "/y") != "/y" || Abs("/etc", "") != "" {
		t.Error("Abs")
	}
	level, format := "", ""
	if err := LogDefaults(&level, &format); err != nil || level != "info" || format != "text" {
		t.Errorf("%q %q %v", level, format, err)
	}
	level = "loud"
	if err := LogDefaults(&level, &format); err == nil {
		t.Error("loud level accepted")
	}
}

func TestKeys(t *testing.T) {
	type tls struct{ Off bool }
	type env struct {
		Deploy string `yaml:"deploy"`
	}
	type raw struct {
		Listen string `yaml:"listen"`
		TLS    *tls   `yaml:"tls"`
		Log    struct {
			Level string `yaml:"level"`
		} `yaml:"log"`
		Labels  map[string]string `yaml:"labels"`
		Params  map[string]any    `yaml:"params"`
		On      *[]string         `yaml:"on"`
		Skipped string
		Serves  []struct {
			Product string `yaml:"product"`
		} `yaml:"serves"`
		Products map[string]struct {
			Environments map[string]*env `yaml:"environments"`
		} `yaml:"products"`
	}
	got := strings.Join(Keys(raw{}), " ")
	want := "listen tls log.level labels params on serves[].product products.<product>.environments.<environment>.deploy"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
