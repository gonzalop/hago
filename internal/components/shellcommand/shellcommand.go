// Package shellcommand implements Home Assistant's shell_command integration
// (homeassistant/components/shell_command): exposes configured shell commands
// as services with Jinja template argument rendering, shlex-based injection
// protection, optional stdout/stderr/returncode responses, and YAML reload.
package shellcommand

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

const (
	// Domain is the shell_command integration domain.
	Domain = "shell_command"
	// ServiceReload is shell_command.reload.
	ServiceReload = "reload"
	// DefaultTimeout is HA's COMMAND_TIMEOUT (60 seconds).
	DefaultTimeout = 60 * time.Second

	reservedReloadIssueID = "reserved_" + ServiceReload
)

// ConfigSchema mirrors shell_command's CONFIG_SCHEMA.
var ConfigSchema = schema.NewDict(schema.AllowExtra,
	schema.F(schema.Optional(Domain), schema.SlugKeys(schema.String)),
)

// Check validates the shell_command: section for internal/checkconfig.
func Check(c *config.Config) (any, error) {
	v, err := ConfigSchema.Validate(c.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	sec, _ := d.GetStr(Domain)
	return sec, nil
}

// HasConfig reports whether configuration.yaml contains a shell_command: section.
func HasConfig(cfg *config.Config) bool {
	if cfg == nil || cfg.Data == nil {
		return false
	}
	_, ok := cfg.Data.GetStr(Domain)
	return ok
}

// Options configures Setup.
type Options struct {
	Hass      *core.Hass
	Auth      *auth.Manager
	Config    *config.Config
	Templates *template.Env
	Issues    *registry.IssueRegistry
	Load      func() (*config.Config, error)
	Timeout   time.Duration
	Offline   bool
	Log       *slog.Logger
}

// Integration manages registered shell_command services.
type Integration struct {
	o        Options
	mu       sync.Mutex
	commands []string
}

// Setup validates shell_command: from YAML, registers command services and
// shell_command.reload.
func Setup(o Options) (*Integration, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	in := &Integration{o: o}

	if HasConfig(o.Config) {
		cmds, err := parseCommands(o.Config)
		if err != nil {
			return nil, fmt.Errorf("shell_command: invalid config: %w", err)
		}
		in.registerCommands(cmds)
	}

	if o.Auth != nil {
		o.Auth.RegisterAdminService(Domain, ServiceReload, nil, func(_ *core.ServiceCall) error {
			in.Reload()
			return nil
		})
	} else if o.Hass != nil {
		o.Hass.Services.Register(Domain, ServiceReload, &core.Service{
			Handler: func(_ context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
				in.Reload()
				return nil, nil
			},
		})
	}
	return in, nil
}

// Reload reloads shell_command: entries from configuration.yaml.
func (in *Integration) Reload() {
	if in.o.Load == nil {
		return
	}
	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("shell_command: error loading configuration.yaml", "err", err)
		return
	}
	var cmds map[string]string
	if HasConfig(cfg) {
		cmds, err = parseCommands(cfg)
		if err != nil {
			in.o.Log.Error("shell_command: invalid configuration", "err", err)
			return
		}
	}

	in.mu.Lock()
	defer in.mu.Unlock()

	old := in.commands
	in.commands = nil
	if in.o.Hass != nil {
		for _, svc := range old {
			in.o.Hass.Services.Remove(Domain, svc)
		}
	}
	if in.o.Issues != nil {
		in.o.Issues.Delete(Domain, reservedReloadIssueID)
	}
	in.registerCommandsLocked(cmds)
}

// Stop unregisters all shell_command services.
func (in *Integration) Stop() {
	if in == nil || in.o.Hass == nil {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()

	cmds := in.commands
	in.commands = nil
	for _, svc := range cmds {
		in.o.Hass.Services.Remove(Domain, svc)
	}
	in.o.Hass.Services.Remove(Domain, ServiceReload)
}

func (in *Integration) registerCommands(cmds map[string]string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.registerCommandsLocked(cmds)
}

func (in *Integration) registerCommandsLocked(cmds map[string]string) {
	if in.o.Hass == nil || len(cmds) == 0 {
		return
	}

	for name, cmdStr := range cmds {
		if name == ServiceReload {
			if in.o.Issues != nil {
				_, _ = in.o.Issues.GetOrCreate(Domain, reservedReloadIssueID, registry.IssueCreate{
					IsFixable:               false,
					Severity:                "error",
					TranslationKey:          "reserved_reload_name",
					TranslationPlaceholders: pyval.DictOf("name", name),
				})
			}
			in.o.Log.Warn("shell_command: skipping entry with reserved name", "name", name)
			continue
		}
		command := cmdStr
		in.o.Hass.Services.Register(Domain, name, &core.Service{
			SupportsResponse: core.ResponseOptional,
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				return in.runCommand(ctx, command, call)
			},
		})
		in.commands = append(in.commands, name)
	}
}

func (in *Integration) runCommand(ctx context.Context, cmdStr string, call *core.ServiceCall) (*pyval.Dict, error) {
	if in.o.Offline {
		if call != nil && call.ReturnResponse {
			return pyval.DictOf("stdout", "", "stderr", "", "returncode", int64(0)), nil
		}
		return nil, nil
	}

	prog, rawArgs, hasSpace := strings.Cut(cmdStr, " ")
	hasTemplate := hasSpace && in.o.Templates != nil && template.IsTemplateString(rawArgs)
	renderedArgs := rawArgs
	if hasTemplate {
		vars := dictToVars(call)
		_, rendered, err := in.o.Templates.RenderHA(rawArgs, vars, template.RenderOptions{ParseResult: false})
		if err != nil {
			in.o.Log.Error("shell_command: error rendering command template", "command", cmdStr, "err", err)
			return nil, fmt.Errorf("shell_command: error rendering command template: %w", err)
		}
		renderedArgs = rendered
	}

	tctx, cancel := context.WithTimeout(ctx, in.o.Timeout)
	defer cancel()

	var cmd *exec.Cmd
	if !hasTemplate {
		// No template used: default HA behavior runs via /bin/sh -c.
		cmd = exec.CommandContext(tctx, "/bin/sh", "-c", cmdStr) //nolint:gosec // user-configured shell_command
	} else {
		// Template used: split with shlex and exec directly (no shell) for security.
		parts, err := shlexSplit(renderedArgs)
		if err != nil {
			return nil, fmt.Errorf("shell_command: parse rendered args for `%s`: %w", cmdStr, err)
		}
		cmd = exec.CommandContext(tctx, prog, parts...) //nolint:gosec // user-configured shell_command
	}

	// Put the command in its own process group so timeout cancellation kills
	// child processes (e.g. pipelines spawned by /bin/sh) as well.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 100 * time.Millisecond

	stdoutBuf := limitedBuffer{limit: maxOutputBytes}
	stderrBuf := limitedBuffer{limit: maxOutputBytes}
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	if errors.Is(tctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("timed out running command: `%s`, after: %d seconds", cmdStr, int(in.o.Timeout.Seconds()))
	}

	returnCode := 0
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			returnCode = exitErr.ExitCode()
		} else {
			return nil, fmt.Errorf("shell_command: error running command `%s`: %w", cmdStr, err)
		}
	}

	stdoutBytes := stdoutBuf.Bytes()
	stderrBytes := stderrBuf.Bytes()
	if stdoutBuf.truncated || stderrBuf.truncated {
		in.o.Log.Warn("shell_command: output truncated", "command", cmdStr, "limit", maxOutputBytes)
	}
	if len(stdoutBytes) > 0 {
		in.o.Log.Debug("shell_command stdout", "command", cmdStr, "returncode", returnCode, "stdout", string(stdoutBytes))
	}
	if len(stderrBytes) > 0 {
		in.o.Log.Debug("shell_command stderr", "command", cmdStr, "returncode", returnCode, "stderr", string(stderrBytes))
	}
	if returnCode != 0 {
		in.o.Log.Error("shell_command: non-zero exit code", "command", cmdStr, "returncode", returnCode)
	}

	if call != nil && call.ReturnResponse {
		if !utf8.Valid(stdoutBytes) || !utf8.Valid(stderrBytes) {
			return nil, fmt.Errorf("shell_command: non-UTF-8 output from `%s`", cmdStr)
		}
		return pyval.DictOf(
			"stdout", strings.TrimSpace(string(stdoutBytes)),
			"stderr", strings.TrimSpace(string(stderrBytes)),
			"returncode", int64(returnCode),
		), nil
	}
	return nil, nil
}

const maxOutputBytes = 4 << 20 // 4 MiB per stream

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > rem {
		p = p[:rem]
		b.truncated = true
	}
	_, _ = b.buf.Write(p)
	return origLen, nil
}

func (b *limitedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

func parseCommands(cfg *config.Config) (map[string]string, error) {
	v, err := ConfigSchema.Validate(cfg.Data)
	if err != nil {
		return nil, err
	}
	top, _ := v.(*pyval.Dict)
	if top == nil {
		return nil, nil
	}
	secRaw, ok := top.GetStr(Domain)
	if !ok || secRaw == nil {
		return nil, nil
	}
	sec, ok := secRaw.(*pyval.Dict)
	if !ok {
		return nil, fmt.Errorf("expected mapping for %s", Domain)
	}
	out := make(map[string]string, sec.Len())
	for i := range sec.Len() {
		k, val := sec.At(i)
		out[pyval.Str(k)] = pyval.Str(val)
	}
	return out, nil
}

func dictToVars(call *core.ServiceCall) map[string]any {
	if call == nil || call.Data == nil || call.Data.Len() == 0 {
		return nil
	}
	vars := make(map[string]any, call.Data.Len())
	for i := range call.Data.Len() {
		k, v := call.Data.At(i)
		vars[pyval.Str(k)] = v
	}
	return vars
}
