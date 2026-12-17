package fn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/yosev/coda/internal/utils"
)

type fnOs struct {
	category FnCategory
}

func (f *fnOs) init(fn *Fn) {
	fn.register("os.name", &FnEntry{
		Handler:     f.os,
		Name:        "Get OS",
		Description: "Get the current operating system",
		Category:    f.category,
		Parameters:  []FnParameter{},
	})
	fn.register("os.arch", &FnEntry{
		Handler:     f.arch,
		Name:        "Get Architecture",
		Description: "Get the current architecture",
		Category:    f.category,
		Parameters:  []FnParameter{},
	})
	fn.register("os.exec", &FnEntry{
		Handler:     f.exec,
		Name:        "Execute Command",
		Description: "Returns output of the command execution",
		Category:    f.category,
		Parameters: []FnParameter{
			{Name: "command", Description: "The command to execute", Mandatory: true},
			{Name: "arguments", Description: "The arguments for the execution", Type: "array", Mandatory: true},
		},
	})
	fn.register("os.env.get", &FnEntry{
		Handler:     f.env,
		Name:        "Get Environment Variable",
		Description: "Get the value of an environment variable",
		Category:    f.category,
		Parameters: []FnParameter{
			{Name: "value", Description: "The name of the environment variable", Mandatory: true},
		},
	})
}

func (f *fnOs) os(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.ReturnRaw(runtime.GOOS), nil
}

func (f *fnOs) arch(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.ReturnRaw(runtime.GOARCH), nil
}

type cmdParams struct {
	Command   string   `json:"command" yaml:"command"`
	Arguments []string `json:"arguments" yaml:"arguments"`
}

func (f *fnOs) exec(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.HandleJSON(j, func(params *cmdParams) (json.RawMessage, error) {
		cmd := exec.CommandContext(ctx, params.Command, params.Arguments...)
		cmd.WaitDelay = execWaitDelay
		var stdOutBuffer bytes.Buffer
		var stdErrBuffer bytes.Buffer
		cmd.Stdout = &stdOutBuffer
		stderrLog := NewLineWriter(ctx, LogDebug, "stderr: ")
		cmd.Stderr = io.MultiWriter(&stdErrBuffer, stderrLog)

		Logf(ctx, LogDebug, "running %s", strings.Join(append([]string{params.Command}, params.Arguments...), " "))
		err := cmd.Run()
		_ = stderrLog.Close()
		stdout := strings.Trim(stdOutBuffer.String(), "\n")
		stderr := strings.Trim(stdErrBuffer.String(), "\n")
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("command %s was stopped: %w", params.Command, ctx.Err())
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return nil, fmt.Errorf("command %s exited with code %d%s", params.Command, exitErr.ExitCode(), outputSuffix(stdout, stderr))
			}
			return nil, err
		}

		res := &struct {
			StdOut string `json:"stdout" yaml:"stdout"`
			StdErr string `json:"stderr" yaml:"stderr"`
			Code   int    `json:"code" yaml:"code"`
		}{StdOut: stdout, StdErr: stderr, Code: cmd.ProcessState.ExitCode()}

		return utils.ReturnRaw(res), nil
	})
}

// execWaitDelay is how long to wait for the output pipes to close once a
// canceled command was killed.
const execWaitDelay = 2 * time.Second

// outputSuffix appends the command's output to an error message, preferring stderr.
func outputSuffix(stdout, stderr string) string {
	switch {
	case stderr != "":
		return ": " + stderr
	case stdout != "":
		return ": " + stdout
	}
	return ""
}

func (f *fnOs) env(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.HandleJSON(j, func(params *stdParams) (json.RawMessage, error) {
		return utils.ReturnRaw(os.Getenv(params.Value)), nil
	})
}
