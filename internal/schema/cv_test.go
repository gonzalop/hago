package schema

import (
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestURLNoPath(t *testing.T) {
	for in, want := range map[any]string{
		" https://a.example.com/ ":   "",
		"http://a.example.com:8123":  "",
		"http://a.example.com:99999": "invalid url",
		"ftp://a.example.com":        "invalid url",
		"http://a\texample.com":      "invalid url",
		"http://":                    "expected a URL",
		"http://a.example.com/x":     "url is not allowed to have a path component",
		int64(5):                     "invalid url",
	} {
		_, err := URLNoPath(in)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestTimePeriod(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{"01:30", "1:30:00"},
		{"+1:2:3.5", "1:02:03.500000"},
		{"-00:00:01.5", "-1 day, 23:59:58.500000"},
		{int64(90), "0:01:30"},
		{"2.5", "0:00:02.500000"},
		{pyval.DictOf("minutes", int64(2), "milliseconds", "5"), "0:02:00.005000"},
		{"abc", "offset abc should be format 'HH:MM', 'HH:MM:SS' or 'HH:MM:SS.F'"},
		{"-1:x", "offset 1:x should be format 'HH:MM', 'HH:MM:SS' or 'HH:MM:SS.F'"},
		{pyval.DictOf("foo", int64(1)), "not a valid option at 'foo'"},
		{"99999999999:00", "Time period is out of range"},
	} {
		got, err := TimePeriod(c.in)
		s := ""
		if err != nil {
			s = err.Error()
		} else {
			s = pyval.Str(got)
		}
		if s != c.want {
			t.Errorf("%v: got %q, want %q", c.in, s, c.want)
		}
	}
}
