package shellcommand

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

func TestShellCommandTemplatePreRenderNoShellFallback(t *testing.T) {
	in := &Integration{
		o: Options{
			Templates: template.NewEnv(),
			Log:       slog.New(slog.DiscardHandler),
			Timeout:   5 * time.Second,
		},
	}

	// If renderedArgs == rawArgs, the old code fell back to `/bin/sh -c`,
	// which would interpret `; echo INJECTED` as a second shell command.
	call := &core.ServiceCall{
		Data:           pyval.DictOf("x", "{{ x }}"),
		ReturnResponse: true,
	}
	res, err := in.runCommand(context.Background(), "/bin/echo {{ x }}; echo INJECTED", call)
	if err != nil {
		t.Fatalf("runCommand: %v", err)
	}
	v, _ := res.Get("stdout")
	stdout := pyval.Str(v)
	// Direct exec of /bin/echo passes `;` and `echo` as literal arguments,
	// so output is a single line containing the semicolon, not a newline + INJECTED.
	if stdout != "{{ x }}; echo INJECTED" {
		t.Fatalf("expected literal echo args without shell execution, got %q", stdout)
	}
}

func TestLimitedBufferTruncatesAtCap(t *testing.T) {
	b := limitedBuffer{limit: 16}
	payload := bytes.Repeat([]byte("a"), 64)
	n, err := b.Write(payload)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("Write returned %d, want %d", n, len(payload))
	}
	if !b.truncated {
		t.Fatal("expected truncated=true")
	}
	if len(b.Bytes()) != 16 {
		t.Fatalf("len(Bytes()) = %d, want 16", len(b.Bytes()))
	}
}
