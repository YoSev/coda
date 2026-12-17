package fn

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
)

// LogLevel says how important a log entry is.
type LogLevel string

const (
	LogDebug LogLevel = "debug" // details, e.g. that an operation started or a request was sent
	LogInfo  LogLevel = "info"  // the normal course of a run
	LogWarn  LogLevel = "warn"  // something went wrong but the run goes on, e.g. a retry
	LogError LogLevel = "error" // something failed
)

// LogLevels are all levels, the least important first.
var LogLevels = []LogLevel{LogDebug, LogInfo, LogWarn, LogError}

// Rank orders the levels: debug 0 … error 3; unknown levels rank as info.
func (l LogLevel) Rank() int {
	for i, level := range LogLevels {
		if level == l {
			return i
		}
	}
	return 1
}

// Logger writes a log entry of the operation a function executes for.
type Logger func(level LogLevel, message string)

type loggerKey struct{}

// WithLogger returns a context whose functions log to logger. The engine sets it for every
// call of a function.
func WithLogger(ctx context.Context, logger Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, logger)
}

// Log writes an entry to the logs of the run, attributed to the operation the function
// executes for; nothing without a logger in ctx (e.g. in tests). Functions use it to tell
// what they do, e.g. the requests they send. Secrets are masked by the engine.
func Log(ctx context.Context, level LogLevel, message string) {
	if logger, ok := ctx.Value(loggerKey{}).(Logger); ok && logger != nil {
		logger(level, message)
	}
}

// Logf is Log with a format.
func Logf(ctx context.Context, level LogLevel, format string, args ...any) {
	Log(ctx, level, fmt.Sprintf(format, args...))
}

// Limits of LineWriter, so a chatty program cannot flood the logs.
const (
	maxLogLines    = 1000
	maxLogLineSize = 4096
)

// LineWriter is an io.Writer that logs every line written to it, e.g. the stderr of a
// program, at level, prefixed with prefix. Lines longer than 4096 bytes are cut, and after
// 1000 lines the rest is counted only. Call Close to log the last line if it does not end
// with a newline, and how many lines were dropped.
type LineWriter struct {
	ctx     context.Context
	level   LogLevel
	prefix  string
	mu      sync.Mutex
	partial bytes.Buffer
	lines   int
	dropped int
}

// NewLineWriter returns a LineWriter logging to the logger of ctx.
func NewLineWriter(ctx context.Context, level LogLevel, prefix string) *LineWriter {
	return &LineWriter{ctx: ctx, level: level, prefix: prefix}
}

func (w *LineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for rest := p; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			w.keep(rest)
			break
		}
		w.keep(rest[:i])
		w.emit()
		rest = rest[i+1:]
	}
	return len(p), nil
}

// keep adds to the current line, at most maxLogLineSize bytes of it.
func (w *LineWriter) keep(b []byte) {
	if room := maxLogLineSize - w.partial.Len(); room > 0 {
		w.partial.Write(b[:min(len(b), room)])
	}
}

func (w *LineWriter) emit() {
	line := strings.TrimRight(w.partial.String(), "\r")
	w.partial.Reset()
	if strings.TrimSpace(line) == "" {
		return
	}
	if w.lines >= maxLogLines {
		w.dropped++
		return
	}
	w.lines++
	Log(w.ctx, w.level, w.prefix+line)
}

// Close logs the unfinished last line and the number of dropped lines.
func (w *LineWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.partial.Len() > 0 {
		w.emit()
	}
	if w.dropped > 0 {
		Logf(w.ctx, LogWarn, "%s%d more lines not logged", w.prefix, w.dropped)
		w.dropped = 0
	}
	return nil
}
