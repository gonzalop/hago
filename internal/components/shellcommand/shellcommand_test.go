package shellcommand

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
)

func loadTestConfig(t *testing.T, dir, yamlText string) *config.Config {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

func TestShlexSplit(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{`a b c`, []string{"a", "b", "c"}},
		{`-i /config/.ssh/id_ed25519 -o 'StrictHostKeyChecking=no' user@192.0.2.10 display_enable`,
			[]string{"-i", "/config/.ssh/id_ed25519", "-o", "StrictHostKeyChecking=no", "user@192.0.2.10", "display_enable"}},
		{`echo "hello \"world\"" ''`, []string{"echo", `hello "world"`, ""}},
		{`a\ b c`, []string{"a b", "c"}},
	}
	for _, tc := range cases {
		got, err := shlexSplit(tc.in)
		if err != nil {
			t.Fatalf("shlexSplit(%q): %v", tc.in, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("shlexSplit(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
	if _, err := shlexSplit(`"unterminated`); err == nil {
		t.Fatal("expected error for unterminated quote")
	}
}

func TestCheckConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := loadTestConfig(t, dir, `
shell_command:
  remote_display_enable: /usr/bin/ssh -i /config/.ssh/id_ed25519 user@192.0.2.10 display_enable
`)
	sec, err := Check(cfg)
	if err != nil || sec == nil {
		t.Fatalf("Check valid: sec=%v err=%v", sec, err)
	}

	badCfg := loadTestConfig(t, t.TempDir(), `
shell_command:
  "Not A Slug": echo hi
`)
	if _, err := Check(badCfg); err == nil {
		t.Fatal("expected error for non-slug key")
	}
}

func TestShellCommandExecutionAndSecurity(t *testing.T) {
	dir := t.TempDir()
	cfg := loadTestConfig(t, dir, `
shell_command:
  pipe_test: printf 'hello world' | tr a-z A-Z
  fail_test: printf 'oops\n' >&2; exit 7
  tmpl_echo: /bin/echo '{{ msg }}'
  slow_cmd: sleep 5
  non_utf8: printf '\377\376'
`)
	h := core.New(core.Options{})
	env := template.NewEnv()
	in, err := Setup(Options{
		Hass:      h,
		Config:    cfg,
		Templates: env,
		Timeout:   250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer in.Stop()

	// 1. Static shell command uses /bin/sh -c (pipes work) and returns stdout/stderr/returncode.
	resp, err := h.Services.Call(context.Background(), Domain, "pipe_test", pyval.NewDict(),
		core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("pipe_test: %v", err)
	}
	if got, _ := resp.GetStr("stdout"); got != "HELLO WORLD" {
		t.Errorf("stdout = %q, want HELLO WORLD", got)
	}
	if got, _ := resp.GetStr("returncode"); got != int64(0) {
		t.Errorf("returncode = %v, want 0", got)
	}

	// 2. Non-zero exit code does not error, reports returncode and stderr.
	resp, err = h.Services.Call(context.Background(), Domain, "fail_test", pyval.NewDict(),
		core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("fail_test: %v", err)
	}
	if got, _ := resp.GetStr("returncode"); got != int64(7) {
		t.Errorf("returncode = %v, want 7", got)
	}
	if got, _ := resp.GetStr("stderr"); got != "oops" {
		t.Errorf("stderr = %q, want oops", got)
	}

	// 3. Templated command uses shlex + exec directly (shell metacharacters are NOT interpreted).
	resp, err = h.Services.Call(context.Background(), Domain, "tmpl_echo",
		pyval.DictOf("msg", "safe; echo PWNED"),
		core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("tmpl_echo: %v", err)
	}
	if got, _ := resp.GetStr("stdout"); got != "safe; echo PWNED" {
		t.Errorf("tmpl_echo stdout = %q, want literal 'safe; echo PWNED'", got)
	}

	// 4. Timeout returns error.
	if _, err := h.Services.Call(context.Background(), Domain, "slow_cmd", pyval.NewDict(),
		core.CallOptions{Blocking: true}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got: %v", err)
	}

	// 5. Non-UTF-8 output errors when ReturnResponse is true.
	if _, err := h.Services.Call(context.Background(), Domain, "non_utf8", pyval.NewDict(),
		core.CallOptions{Blocking: true, ReturnResponse: true}); err == nil || !strings.Contains(err.Error(), "non-UTF-8") {
		t.Fatalf("expected non-UTF-8 error, got: %v", err)
	}
}

func TestShellCommandReloadAndReservedName(t *testing.T) {
	dir := t.TempDir()
	cfg := loadTestConfig(t, dir, `
shell_command:
  reload: echo should_be_skipped
  cmd_one: echo one
`)
	h := core.New(core.Options{})
	issues := registry.New(h, registry.Options{}).Issues
	in, err := Setup(Options{
		Hass:   h,
		Config: cfg,
		Issues: issues,
		Load:   func() (*config.Config, error) { return config.Load(dir, nil) },
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer in.Stop()

	if !h.Services.Has(Domain, "cmd_one") {
		t.Fatal("cmd_one not registered")
	}
	if issues.Get(Domain, reservedReloadIssueID) == nil {
		t.Fatal("expected reserved_reload issue to be created")
	}

	// Update YAML: remove reserved reload & cmd_one, add cmd_two.
	_ = loadTestConfig(t, dir, `
shell_command:
  cmd_two: echo two
`)
	if _, err := h.Services.Call(context.Background(), Domain, ServiceReload, pyval.NewDict(),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if h.Services.Has(Domain, "cmd_one") {
		t.Error("cmd_one should have been removed on reload")
	}
	if !h.Services.Has(Domain, "cmd_two") {
		t.Error("cmd_two should have been added on reload")
	}
	if issues.Get(Domain, reservedReloadIssueID) != nil {
		t.Error("reserved_reload issue should have been cleared on reload")
	}
}
