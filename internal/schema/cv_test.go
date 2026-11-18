package schema

import "testing"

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
