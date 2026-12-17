package coda

import (
	"fmt"
	"time"

	"github.com/yosev/coda/pkg/fn"
)

type LogType string

const (
	LogTypeInfo      LogType = "info"      // general messages about the run
	LogTypeOperation LogType = "operation" // the outcome of an executed operation
)

// LogOutcome is only set when something did not succeed: an entry without
// an outcome is successful.
type LogOutcome string

const (
	LogOutcomeFailure LogOutcome = "failure"
)

// LogEntry is a single entry of a run's logs. Operation, Action, Name,
// DurationMs, Async and Attempts are only set for entries of type "operation".
type LogEntry struct {
	Type       LogType    `json:"type" yaml:"type"`
	Time       time.Time  `json:"time" yaml:"time"`
	Message    string     `json:"message" yaml:"message"`
	Outcome    LogOutcome `json:"outcome,omitempty" yaml:"outcome,omitempty"` // empty = success
	Error      string     `json:"error,omitempty" yaml:"error,omitempty"`
	Operation  string     `json:"operation,omitempty" yaml:"operation,omitempty"`     // operation uid
	Action     string     `json:"action,omitempty" yaml:"action,omitempty"`           // e.g. "thirdparty.call"
	Name       string     `json:"name,omitempty" yaml:"name,omitempty"`               // e.g. "thirdparty: greet"
	DurationMs float64    `json:"duration_ms,omitempty" yaml:"duration_ms,omitempty"` // runtime of the operation
	Async      bool       `json:"async,omitempty" yaml:"async,omitempty"`
	Attempts   int        `json:"attempts,omitempty" yaml:"attempts,omitempty"` // only set when the operation was retried
}

func (c *Coda) addLog(entry LogEntry) {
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
	c.addLog(LogEntry{Type: LogTypeInfo, Time: time.Now(), Message: msg})
}

// logOperation logs the outcome of an executed operation. action is nil
// when the operation's action does not exist.
// attempts is the number of times the function was called.
func (c *Coda) logOperation(uid string, op Operation, action *fn.FnEntry, start time.Time, attempts int, err error) {
	since := time.Since(start)
	entry := LogEntry{
		Type:       LogTypeOperation,
		Time:       time.Now(),
		Operation:  uid,
		Action:     op.Action,
		DurationMs: float64(since.Microseconds()) / 1000,
		Async:      op.Async,
	}
	if attempts > 1 {
		entry.Attempts = attempts
	}

	if action != nil {
		entry.Name = action.Name
		if action.LogName != nil {
			if n := action.LogName(op.Params); n != "" {
				entry.Name = n
			}
		}
	}
	label := entry.Name
	if label == "" {
		label = op.Action
	}

	if err != nil {
		entry.Outcome = LogOutcomeFailure
		entry.Error = err.Error()
		entry.Message = fmt.Sprintf("operation '%s' (%s) failed after %s", uid, label, since)
	} else {
		entry.Message = fmt.Sprintf("operation '%s' (%s) succeeded after %s", uid, label, since)
	}
	c.addLog(entry)
}

// logs returns a copy of the logs, safe to read while async operations still write.
func (c *Coda) logs() []LogEntry {
	c.logMutex.Lock()
	defer c.logMutex.Unlock()
	return append([]LogEntry(nil), c.Logs...)
}
