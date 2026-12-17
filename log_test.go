package coda

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func findLog(t *testing.T, c *Coda, uid string) LogEntry {
	t.Helper()
	// async operations log when they finish, which may be after Run returned
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, entry := range c.logs() {
			if entry.Operation == uid {
				return entry
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no log entry for operation %q", uid)
	return LogEntry{}
}

func TestOperationLogs(t *testing.T) {
	c, err := New().FromJson(`{
		"operations": {
			"upper": {
				"entrypoint": true,
				"action": "string.upper",
				"params": {"value": "hello"},
				"store": "upper",
				"onSuccess": "missingFile"
			},
			"missingFile": {
				"action": "file.size",
				"params": {"source": "/does/not/exist"},
				"onFail": "asyncMissingFile"
			},
			"asyncMissingFile": {
				"action": "file.size",
				"params": {"source": "/does/not/exist/either"},
				"async": true
			}
		}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}

	ok := findLog(t, c, "upper")
	if ok.Type != LogTypeOperation || ok.Outcome != "" || ok.Error != "" || ok.Action != "string.upper" || ok.Name == "" || ok.Time.IsZero() {
		t.Errorf("unexpected success entry: %+v", ok)
	}

	failed := findLog(t, c, "missingFile")
	if failed.Outcome != LogOutcomeFailure || failed.Error == "" {
		t.Errorf("expected failure with error, got %+v", failed)
	}

	async := findLog(t, c, "asyncMissingFile")
	if async.Outcome != LogOutcomeFailure || async.Error == "" || !async.Async {
		t.Errorf("expected async failure with error, got %+v", async)
	}

	general := c.logs()[0]
	if general.Type != LogTypeInfo || general.Operation != "" || general.Outcome != "" || general.Message == "" {
		t.Errorf("unexpected general entry: %+v", general)
	}
}

// TestOnLog hands over every entry once, in the order of Logs, never concurrently, also
// those of async operations and those added before OnLog was set.
func TestOnLog(t *testing.T) {
	c, err := New().FromJson(`{
		"coda": {"logs": true},
		"operations": {
			"first": {"entrypoint": true, "action": "string.upper", "params": {"value": "a"}, "onSuccess": "fanOut"},
			"fanOut": {"action": "string.upper", "params": {"value": "b"}, "onSuccess": "a1"},
			"a1": {"action": "time.sleep", "params": {"value": 20}, "async": true, "onSuccess": "a2"},
			"a2": {"action": "time.sleep", "params": {"value": 20}, "async": true, "onSuccess": "a3"},
			"a3": {"action": "time.sleep", "params": {"value": 20}, "async": true, "onSuccess": "last"},
			"last": {"action": "file.size", "params": {"source": "/does/not/exist"}}
		}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	var (
		got     []LogEntry
		calling atomic.Int32
	)
	c.OnLog(func(entry LogEntry) {
		if calling.Add(1) != 1 {
			t.Error("called concurrently")
		}
		defer calling.Add(-1)
		got = append(got, entry)
		_ = c.ToDto() // reading the result from f must not deadlock
	})
	if len(got) != 1 || got[0].Message != "initialized new coda instance from json" {
		t.Fatalf("entries before OnLog: %+v", got)
	}
	if err := c.Run(); err == nil {
		t.Fatal("the last operation should fail the run")
	}
	logs := c.logs()
	if !reflect.DeepEqual(got, logs) {
		t.Fatalf("handed over %d entries, Logs has %d:\n%+v\n%+v", len(got), len(logs), got, logs)
	}
	ops := map[string]bool{}
	for _, entry := range got {
		ops[entry.Operation] = true
	}
	for _, uid := range []string{"first", "fanOut", "a1", "a2", "a3", "last"} {
		if !ops[uid] {
			t.Errorf("no entry for %q", uid)
		}
	}

	c.OnLog(nil)
	c.debug("after")
	if len(got) != len(logs) {
		t.Error("called after OnLog(nil)")
	}
}

// TestOnLogStreams hands over an entry when its operation ends, not when the run ends.
func TestOnLogStreams(t *testing.T) {
	c, err := New().FromJson(`{"operations": {
		"quick": {"entrypoint": true, "action": "string.upper", "params": {"value": "a"}, "onSuccess": "slow"},
		"slow": {"action": "time.sleep", "params": {"value": 300}}
	}}`)
	if err != nil {
		t.Fatal(err)
	}
	quick := make(chan time.Time, 1)
	c.OnLog(func(entry LogEntry) {
		if entry.Operation == "quick" {
			quick <- time.Now()
		}
	})
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(<-quick); d < 250*time.Millisecond {
		t.Errorf("the entry of quick came %s before the run ended, want about 300ms", d)
	}
}
