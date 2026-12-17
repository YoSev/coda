// Package thirdparty implements the coda third-party protocol: coda starts an
// external program, sends it one JSON request on stdin and reads one JSON
// response from stdout.
//
//	stdin  → {"fn": "...", "args": {...}, "store"?: {...}, "secrets"?: {...}}   then EOF
//	stdout ← {"result": <any json>}  |  {"error": "<message>"}
//	stderr ← free-form logs
//	exit   0 = stdout is parsed, anything else = failure
//
// A new process is started for every call.
package thirdparty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const (
	// DefaultTimeout applies when Command.Timeout is zero.
	DefaultTimeout = 60 * time.Second
	// MaxStdoutBytes caps the response size. Larger responses fail the call.
	MaxStdoutBytes = 16 << 20
	// maxStderrBytes caps how much stderr is kept for error messages.
	maxStderrBytes = 64 << 10
	// waitDelay is how long to wait for the pipes to close once the process was killed.
	waitDelay = 2 * time.Second
)

// Request is written to the program's stdin.
// Store and Secrets are omitted entirely unless the caller chose to send them.
type Request struct {
	Fn      string          `json:"fn"`
	Args    json.RawMessage `json:"args"`
	Store   json.RawMessage `json:"store,omitempty"`
	Secrets json.RawMessage `json:"secrets,omitempty"`
}

// Command describes the program to start.
type Command struct {
	Path      string
	Arguments []string
	Dir       string        // working directory; empty = inherit
	Timeout   time.Duration // 0 = DefaultTimeout
	// Log, if set, also gets everything the program writes to stderr, as it writes it; it is
	// closed when the program ended.
	Log io.WriteCloser
}

// Call runs the program once, sends req and returns the "result" value.
// Every failure (start error, timeout, non-zero exit, invalid or oversized
// output, an "error" response) is returned as an error.
func Call(ctx context.Context, c Command, req *Request) (json.RawMessage, error) {
	if c.Path == "" {
		return nil, errors.New("missing command")
	}
	if req.Fn == "" {
		return nil, errors.New("missing fn")
	}
	if len(req.Args) == 0 {
		req.Args = json.RawMessage("{}")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to encode request: %w", err)
	}

	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, c.Path, c.Arguments...)
	cmd.Dir = c.Dir
	cmd.Stdin = bytes.NewReader(payload) // EOF after the request
	stdout := &cappedBuffer{max: MaxStdoutBytes}
	stderr := &cappedBuffer{max: maxStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if c.Log != nil {
		cmd.Stderr = io.MultiWriter(stderr, c.Log)
		defer c.Log.Close()
	}
	cmd.WaitDelay = waitDelay
	killProcessGroup(cmd) // also kill whatever the program started itself

	runErr := cmd.Run()

	switch {
	case runErr != nil && ctx.Err() == context.DeadlineExceeded:
		return nil, fmt.Errorf("%s timed out after %s%s", describe(c, req), timeout, stderrSuffix(stderr))
	case runErr != nil && ctx.Err() == context.Canceled:
		return nil, fmt.Errorf("%s was canceled%s", describe(c, req), stderrSuffix(stderr))
	case runErr != nil:
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			return nil, fmt.Errorf("%s exited with code %d%s", describe(c, req), exitErr.ExitCode(), stderrSuffix(stderr))
		}
		return nil, fmt.Errorf("%s failed to run: %v", describe(c, req), runErr)
	case stdout.overflow:
		return nil, fmt.Errorf("%s returned more than %d bytes", describe(c, req), MaxStdoutBytes)
	}

	return parseResponse(stdout.Bytes(), describe(c, req))
}

// parseResponse extracts "result" or turns "error" into a Go error.
func parseResponse(out []byte, who string) (json.RawMessage, error) {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil, fmt.Errorf("%s returned no response on stdout", who)
	}

	var resp map[string]json.RawMessage
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%s returned invalid JSON on stdout: %q", who, preview(out))
	}

	if raw, ok := resp["error"]; ok && string(raw) != "null" {
		var msg string
		if json.Unmarshal(raw, &msg) != nil {
			msg = string(raw) // not a string: show it as-is
		}
		return nil, fmt.Errorf("%s: %s", who, msg)
	}
	if raw, ok := resp["result"]; ok {
		return raw, nil
	}
	return nil, fmt.Errorf("%s returned neither \"result\" nor \"error\": %q", who, preview(out))
}

func describe(c Command, req *Request) string {
	return fmt.Sprintf("third-party %s (fn %q)", c.Path, req.Fn)
}

func stderrSuffix(b *cappedBuffer) string {
	s := strings.TrimSpace(b.String())
	if s == "" {
		return ""
	}
	return ": " + s
}

func preview(b []byte) string {
	const n = 200
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}

// cappedBuffer keeps at most max bytes and silently drops the rest, so the
// program never blocks on a full pipe. overflow reports whether data was dropped.
type cappedBuffer struct {
	bytes.Buffer
	max      int
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room < len(p) {
		b.overflow = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Buffer.Write(p)
}
