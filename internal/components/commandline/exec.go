package commandline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/gonzalop/hago/internal/components/shellcommand"
	"github.com/gonzalop/hago/internal/template"
)

const (
	execFailedCode = 127
	maxOutputBytes = 4 << 20 // 4 MiB
)

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

var assignmentPrefixRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// resolvedCommand is either a shell string or an argv slice for direct exec.
type resolvedCommand struct {
	shell string
	argv  []string
}

func (c resolvedCommand) String() string {
	if len(c.argv) > 0 {
		return strings.Join(c.argv, " ")
	}
	return c.shell
}

func isShellFeatureChar(c byte) bool {
	switch c {
	case '|', '&', ';', '<', '>', '(', ')', '$', '`', '*', '?', '[', ']', '{', '}', '~', '#', '\n':
		return true
	}
	return false
}

// hasShellFeatures mirrors HA's command_line/utils.py::_has_shell_features.
func hasShellFeatures(command string) bool {
	var quote byte
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		if c == '\\' {
			var escaped byte
			if i+1 < len(command) {
				i++
				escaped = command[i]
			}
			if escaped == '\n' || (quote == '"' && (escaped == '$' || escaped == '`')) {
				return true
			}
			continue
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			} else if c == '$' || c == '`' {
				return true
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
		} else if isShellFeatureChar(c) {
			return true
		}
	}
	return false
}

// renderTemplateArgs mirrors HA's command_line/utils.py::render_template_args.
func renderTemplateArgs(env *template.Env, command string, log *slog.Logger) (resolvedCommand, bool) {
	prog, args, hasSpace := strings.Cut(command, " ")
	if !hasSpace || env == nil || !template.IsTemplateString(args) {
		return resolvedCommand{shell: command}, true
	}

	_, renderedArgs, err := env.RenderHA(args, map[string]any{"arguments": args}, template.RenderOptions{ParseResult: false})
	if err != nil {
		if log != nil {
			log.Error("command_line: error rendering command template", "error", err)
		}
		return resolvedCommand{}, false
	}
	if renderedArgs == args {
		return resolvedCommand{shell: command}, true
	}

	assembled := prog + " " + renderedArgs
	if hasShellFeatures(assembled) {
		return resolvedCommand{shell: assembled}, true
	}
	argv, err := shellcommand.ShlexSplit(assembled)
	if err != nil {
		if log != nil {
			log.Error("command_line: error parsing command", "command", assembled, "error", err)
		}
		return resolvedCommand{}, false
	}
	if len(argv) == 0 {
		return resolvedCommand{shell: assembled}, true
	}
	if assignmentPrefixRe.MatchString(argv[0]) {
		return resolvedCommand{shell: assembled}, true
	}
	return resolvedCommand{argv: argv}, true
}

type runResult struct {
	exitCode  int
	stdout    []byte
	timedOut  bool
	truncated bool
}

func runShellCommand(ctx context.Context, cmd resolvedCommand, timeout time.Duration, stdin []byte, captureStdout bool) (runResult, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var c *exec.Cmd
	if len(cmd.argv) > 0 {
		c = exec.CommandContext(runCtx, cmd.argv[0], cmd.argv[1:]...) //nolint:gosec // user-configured command_line
	} else {
		c = exec.CommandContext(runCtx, "/bin/sh", "-c", cmd.shell) //nolint:gosec // user-configured command_line
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		if c.Process != nil {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	c.WaitDelay = 200 * time.Millisecond

	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	outBuf := limitedBuffer{limit: maxOutputBytes}
	if captureStdout {
		c.Stdout = &outBuf
	}

	err := c.Run()
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return runResult{exitCode: -1, timedOut: true}, context.DeadlineExceeded
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return runResult{exitCode: exitErr.ExitCode(), stdout: outBuf.Bytes(), truncated: outBuf.truncated}, nil
		}
		return runResult{exitCode: execFailedCode}, err
	}
	return runResult{exitCode: 0, stdout: outBuf.Bytes(), truncated: outBuf.truncated}, nil
}

func callShellWithTimeout(ctx context.Context, cmd resolvedCommand, timeout time.Duration, logReturnCode bool, log *slog.Logger) int {
	res, err := runShellCommand(ctx, cmd, timeout, nil, false)
	if err != nil {
		if res.timedOut {
			if log != nil {
				log.Error("command_line: timeout for command", "command", cmd.String())
			}
			return -1
		}
		if log != nil {
			log.Error("command_line: error trying to exec command", "command", cmd.String(), "error", err)
		}
		return execFailedCode
	}
	if res.exitCode == execFailedCode {
		if log != nil {
			log.Error("command_line: error trying to exec command", "command", cmd.String())
		}
	} else if logReturnCode && res.exitCode != 0 {
		if log != nil {
			log.Error("command_line: command failed", "return_code", res.exitCode, "command", cmd.String())
		}
	}
	return res.exitCode
}

func checkOutputOrLog(ctx context.Context, cmd resolvedCommand, timeout time.Duration, log *slog.Logger) (*string, bool) {
	res, err := runShellCommand(ctx, cmd, timeout, nil, true)
	if err != nil {
		if res.timedOut {
			if log != nil {
				log.Error("command_line: timeout for command", "command", cmd.String())
			}
		} else if log != nil {
			log.Error("command_line: error executing command", "command", cmd.String(), "error", err)
		}
		return nil, false
	}
	if res.truncated && log != nil {
		log.Warn("command_line: stdout truncated", "command", cmd.String(), "limit", maxOutputBytes)
	}
	if res.exitCode != 0 {
		if log != nil {
			log.Error("command_line: command failed", "return_code", res.exitCode, "command", cmd.String())
		}
		return nil, false
	}
	s := strings.TrimSpace(string(res.stdout))
	return &s, true
}

func formatCommandError(cmd resolvedCommand, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("timeout for command: %s", cmd.String())
	}
	return fmt.Errorf("error trying to exec command %s: %w", cmd.String(), err)
}
