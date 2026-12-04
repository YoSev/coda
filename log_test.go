package coda

import (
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
