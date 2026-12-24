package coda

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/yosev/coda/pkg/fn"
)

type LogType string

const (
	LogTypeInfo      LogType = "info"      // general messages about the run
	LogTypeStart     LogType = "start"     // an operation started (level debug)
	LogTypeFunction  LogType = "function"  // written by the function of an operation while it executes
	LogTypeOperation LogType = "operation" // the outcome of an executed operation
)

// LogLevel says how important an entry is: debug, info, warn or error. The setting
// coda.logLevel is the least important level written (default info).
type LogLevel = fn.LogLevel

const (
	LogLevelDebug = fn.LogDebug // details: operations starting, requests sent, …
	LogLevelInfo  = fn.LogInfo  // the normal course of the run
	LogLevelWarn  = fn.LogWarn  // something went wrong but the run goes on, e.g. a retry
	LogLevelError = fn.LogError // something failed
)

// DefaultLogLevel applies when coda.logLevel is not set.
const DefaultLogLevel = LogLevelInfo

// LogOutcome is only set when something did not succeed: an entry without
// an outcome is successful.
type LogOutcome string

const (
	LogOutcomeFailure LogOutcome = "failure"
)

// LogEntry is a single entry of a run's logs. Operation, Action, Name and Execution are set
// for the entries of an operation (types start, function and operation, and retries);
// DurationMs, Async and Attempts for its outcome (type operation).
type LogEntry struct {
	Type       LogType    `json:"type" yaml:"type"`
	Level      LogLevel   `json:"level" yaml:"level"`
	Time       time.Time  `json:"time" yaml:"time"`
	Message    string     `json:"message" yaml:"message"`
	Outcome    LogOutcome `json:"outcome,omitempty" yaml:"outcome,omitempty"` // empty = success
	Error      string     `json:"error,omitempty" yaml:"error,omitempty"`
	Operation  string     `json:"operation,omitempty" yaml:"operation,omitempty"`     // operation uid
	Action     string     `json:"action,omitempty" yaml:"action,omitempty"`           // e.g. "thirdparty.call"
	Name       string     `json:"name,omitempty" yaml:"name,omitempty"`               // e.g. "thirdparty: greet"
	Execution  int        `json:"execution,omitempty" yaml:"execution,omitempty"`     // counts the executions of the operation in the run, from 1 (loops)
	DurationMs float64    `json:"duration_ms,omitempty" yaml:"duration_ms,omitempty"` // runtime of the operation
	Async      bool       `json:"async,omitempty" yaml:"async,omitempty"`
	Attempts   int        `json:"attempts,omitempty" yaml:"attempts,omitempty"` // only set when the operation was retried
}

// logLevel is the least important level written.
func (c *Coda) logLevel() LogLevel {
	if c.Coda != nil && c.Coda.LogLevel != "" {
		return c.Coda.LogLevel
	}
	return DefaultLogLevel
}

// redactSecrets replaces the values of the run's confidential secrets (all but those of
// coda.plaintextSecrets) in the entry's texts with "***":
// error messages, the logs of functions and names made from params may quote them, e.g. in
// a URL.
func (c *Coda) redactSecrets(entry *LogEntry) {
	c.mutex.RLock()
	secrets := c.Secrets
	defer c.mutex.RUnlock()
	if len(secrets) == 0 {
		return
	}
	plaintext := c.plaintextSecrets()
	entry.Message = fn.RedactConfidential(entry.Message, secrets, plaintext)
	entry.Error = fn.RedactConfidential(entry.Error, secrets, plaintext)
	entry.Name = fn.RedactConfidential(entry.Name, secrets, plaintext) // named after the resolved params (LogName)
}

// plaintextSecrets returns the paths of the secrets that are not confidential; under mutex.
func (c *Coda) plaintextSecrets() []string {
	if c.Coda == nil {
		return nil
	}
	return c.Coda.PlaintextSecrets
}

// addLog writes an entry, unless its level is below coda.logLevel.
func (c *Coda) addLog(entry LogEntry) {
	if entry.Level == "" {
		entry.Level = LogLevelInfo
	}
	if entry.Level.Rank() < c.logLevel().Rank() {
		return
	}
	c.redactSecrets(&entry)
	c.emitMutex.Lock()
	defer c.emitMutex.Unlock()
	c.logMutex.Lock()
	c.Logs = append(c.Logs, entry)
	f := c.onLog
	c.logMutex.Unlock()
	if f != nil {
		f(entry)
	}
}

// OnLog calls f with every log entry as it is added to Logs, e.g. to stream the logs of a
// run while it executes. f first gets the entries added so far (loading a workflow adds
// one), so it sees all of them no matter when it is set; nil stops the calls.
//
// f is called in the order of Logs and never concurrently, but from the goroutines of the
// run, async operations included, and while it runs, no other entry can be added: hand the
// entry over (e.g. to a buffer or channel) instead of doing slow work such as network calls.
// f may call ToDto or Marshal.
func (c *Coda) OnLog(f func(LogEntry)) {
	c.emitMutex.Lock()
	defer c.emitMutex.Unlock()
	c.logMutex.Lock()
	c.onLog = f
	existing := append([]LogEntry(nil), c.Logs...)
	c.logMutex.Unlock()
	if f != nil {
		for _, entry := range existing {
			f(entry)
		}
	}
}

// debug logs a general message about the run.
func (c *Coda) debug(msg string) {
	c.addLog(LogEntry{Type: LogTypeInfo, Level: LogLevelInfo, Time: time.Now(), Message: msg})
}

// opLog writes the entries of one execution of an operation.
type opLog struct {
	c         *Coda
	uid       string
	op        Operation
	action    *fn.FnEntry // nil if the action does not exist
	execution int
}

// newOpLog counts an execution of the operation.
func (c *Coda) newOpLog(uid string, op Operation, action *fn.FnEntry) *opLog {
	c.logMutex.Lock()
	c.executions[uid]++
	n := c.executions[uid]
	c.logMutex.Unlock()
	return &opLog{c: c, uid: uid, op: op, action: action, execution: n}
}

// name is the readable name of the operation's function, e.g. "thirdparty: greet". Call it
// once the params are resolved.
func (l *opLog) name() string {
	if l.action == nil {
		return ""
	}
	if l.action.LogName != nil {
		if n := l.action.LogName(l.op.Params); n != "" {
			return n
		}
	}
	return l.action.Name
}

// label names the operation in messages, e.g. "'fetch' (HTTP Request)" or, from the second
// execution on, "'fetch' #2 (HTTP Request)".
func (l *opLog) label() string {
	label := l.name()
	if label == "" {
		label = l.op.Action
	}
	if l.execution > 1 {
		return fmt.Sprintf("'%s' #%d (%s)", l.uid, l.execution, label)
	}
	return fmt.Sprintf("'%s' (%s)", l.uid, label)
}

func (l *opLog) entry(typ LogType, level LogLevel, msg string) LogEntry {
	return LogEntry{
		Type: typ, Level: level, Time: time.Now(), Message: msg,
		Operation: l.uid, Action: l.op.Action, Name: l.name(), Execution: l.execution,
	}
}

// started logs that the operation starts executing its function.
func (l *opLog) started() {
	msg := "operation " + l.label() + " started"
	if l.op.Async {
		msg += " in the background"
	}
	e := l.entry(LogTypeStart, LogLevelDebug, msg)
	e.Async = l.op.Async
	l.c.addLog(e)
}

// retrying logs a failed attempt that is tried again.
func (l *opLog) retrying(attempt, attempts int, delay time.Duration, err error) {
	l.c.addLog(l.entry(LogTypeInfo, LogLevelWarn, fmt.Sprintf("operation %s failed (attempt %d of %d), retrying in %s: %v", l.label(), attempt, attempts, delay, err)))
}

// logger is the logger of the function, see fn.Log. It writes nothing once closed is
// set: a function abandoned after a timeout may still run.
func (l *opLog) logger(closed *atomic.Bool) fn.Logger {
	return func(level LogLevel, message string) {
		if !closed.Load() {
			l.c.addLog(l.entry(LogTypeFunction, level, message))
		}
	}
}

// finished logs the outcome of the operation. attempts is the number of times the function
// was called.
func (l *opLog) finished(start time.Time, attempts int, err error) {
	since := time.Since(start)
	entry := l.entry(LogTypeOperation, LogLevelInfo, "")
	entry.DurationMs = float64(since.Microseconds()) / 1000
	entry.Async = l.op.Async
	if attempts > 1 {
		entry.Attempts = attempts
	}
	if err != nil {
		entry.Level = LogLevelError
		entry.Outcome = LogOutcomeFailure
		entry.Error = err.Error()
		entry.Message = fmt.Sprintf("operation %s failed after %s", l.label(), since)
	} else {
		entry.Message = fmt.Sprintf("operation %s succeeded after %s", l.label(), since)
	}
	l.c.addLog(entry)
}

// logs returns a copy of the logs, safe to read while async operations still write.
func (c *Coda) logs() []LogEntry {
	c.logMutex.Lock()
	defer c.logMutex.Unlock()
	return append([]LogEntry(nil), c.Logs...)
}
