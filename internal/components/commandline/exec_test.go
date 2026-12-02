package commandline

import (
	"reflect"
	"testing"

	"github.com/gonzalop/hago/internal/template"
)

func TestRenderTemplateArgs(t *testing.T) {
	env := template.NewHAEnv()

	tests := []struct {
		name      string
		cmd       string
		wantOK    bool
		wantShell string
		wantArgv  []string
	}{
		{
			name:      "no template stays on shell path",
			cmd:       "echo hello | cat",
			wantOK:    true,
			wantShell: "echo hello | cat",
		},
		{
			name:     "safe templated arg uses direct exec",
			cmd:      `echo {{ "hello world" }}`,
			wantOK:   true,
			wantArgv: []string{"echo", "hello", "world"},
		},
		{
			name:     "quoted metacharacter stays on exec path",
			cmd:      `echo '{{ "a|b" }}'`,
			wantOK:   true,
			wantArgv: []string{"echo", "a|b"},
		},
		{
			name:      "unquoted pipe falls back to shell",
			cmd:       `echo {{ "hi" }} | tr a-z A-Z`,
			wantOK:    true,
			wantShell: "echo hi | tr a-z A-Z",
		},
		{
			name:      "leading env assignment falls back to shell",
			cmd:       `FOO=1 {{ "env" }}`,
			wantOK:    true,
			wantShell: "FOO=1 env",
		},
		{
			name:   "unbalanced quote in rendered args fails",
			cmd:    `echo {{ "it's" }}`,
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := renderTemplateArgs(env, tc.cmd, nil)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (got=%+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.shell != tc.wantShell || !reflect.DeepEqual(got.argv, tc.wantArgv) {
				t.Fatalf("got %+v, want shell=%q argv=%v", got, tc.wantShell, tc.wantArgv)
			}
		})
	}
}

func TestLimitedBufferTruncation(t *testing.T) {
	b := limitedBuffer{limit: 5}
	n, err := b.Write([]byte("abcdefgh"))
	if err != nil || n != 8 {
		t.Fatalf("Write = (%d, %v), want (8, nil)", n, err)
	}
	if !b.truncated {
		t.Fatalf("expected truncated=true")
	}
	if string(b.Bytes()) != "abcde" {
		t.Fatalf("Bytes = %q, want %q", string(b.Bytes()), "abcde")
	}
}
