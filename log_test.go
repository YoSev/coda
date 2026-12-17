package coda

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yosev/coda/pkg/fn"
)

// findLog returns the outcome entry of an operation.
func findLog(t *testing.T, c *Coda, uid string) LogEntry {
	t.Helper()
	// async operations log when they finish, which may be after Run returned
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, entry := range c.logs() {
			if entry.Operation == uid && entry.Type == LogTypeOperation {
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

// TestLogLevels writes start entries and function logs only at level debug, numbers the
// executions of an operation and gives every entry a level.
func TestLogLevels(t *testing.T) {
	doc := func(level string) string {
		return `{"coda": {"logLevel": "` + level + `"}, "store": {"n": 0}, "operations": {
			"loop": {"entrypoint": true, "action": "math.inc", "params": {"value": "${store.n}"}, "store": "n", "onSuccess": "check"},
			"check": {"action": "utils.compare", "params": {"left": "${store.n}", "operator": "lt", "right": 3}, "onSuccess": "loop", "onFail": "cmd"},
			"cmd": {"action": "os.exec", "params": {"command": "sh", "arguments": ["-c", "echo line one >&2; echo line two >&2"]}}
		}}`
	}
	c := mustLoad(t, doc("debug"))
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	var starts, executions []int
	var stderr []string
	for _, e := range c.logs() {
		if e.Level == "" {
			t.Errorf("entry without level: %+v", e)
		}
		switch {
		case e.Type == LogTypeStart && e.Operation == "loop":
			starts = append(starts, e.Execution)
		case e.Type == LogTypeOperation && e.Operation == "loop":
			executions = append(executions, e.Execution)
		case e.Type == LogTypeFunction && e.Operation == "cmd" && strings.HasPrefix(e.Message, "stderr: "):
			stderr = append(stderr, e.Message)
		}
	}
	if fmt.Sprint(starts) != "[1 2 3]" || fmt.Sprint(executions) != "[1 2 3]" {
		t.Errorf("executions of loop: started %v, finished %v", starts, executions)
	}
	if fmt.Sprint(stderr) != "[stderr: line one stderr: line two]" {
		t.Errorf("stderr entries %q", stderr)
	}
	if e := findLog(t, c, "loop"); e.Level != LogLevelInfo {
		t.Errorf("outcome %+v", e)
	}
	var last LogEntry // the last check, which ended the loop
	for _, e := range c.logs() {
		if e.Type == LogTypeOperation && e.Operation == "check" {
			last = e
		}
	}
	if e := last; e.Execution != 3 || e.Outcome != LogOutcomeFailure || e.Level != LogLevelError || !strings.Contains(e.Message, "'check' #3") {
		t.Errorf("last check %+v", e)
	}

	c = mustLoad(t, doc("info")) // the default
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	for _, e := range c.logs() {
		if e.Level.Rank() < LogLevelInfo.Rank() || e.Type == LogTypeStart || e.Type == LogTypeFunction {
			t.Errorf("entry below info: %+v", e)
		}
	}
	if _, err := New().FromJson(`{"coda": {"logLevel": "loud"}, "operations": {}}`); err == nil {
		t.Error("unknown logLevel accepted")
	}
}

// TestFunctionLogs attributes the logs of a function to its operation, masks secrets and
// drops what an abandoned function logs after its timeout.
func TestFunctionLogs(t *testing.T) {
	release := make(chan struct{})
	call := func(slow bool) fn.Handler {
		return func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			fn.Log(ctx, fn.LogInfo, "calling https://api.example.com/?token=s3cr3t-value")
			if slow {
				<-release
				fn.Log(ctx, fn.LogInfo, "too late")
			}
			return json.RawMessage(`"ok"`), nil
		}
	}
	quick, slow := registerTestFn(t, call(false)), registerTestFn(t, call(true))
	c := mustLoad(t, `{"secrets": {"token": "s3cr3t-value"}, "operations": {
		"call": {"entrypoint": true, "action": "`+quick+`", "onSuccess": "slow"},
		"slow": {"action": "`+slow+`", "timeout": 50}
	}}`)
	err := c.Run()
	close(release)
	if err == nil {
		t.Fatal("slow should time out")
	}
	time.Sleep(50 * time.Millisecond) // the abandoned function logs now
	var got []string
	for _, e := range c.logs() {
		if e.Type == LogTypeFunction {
			got = append(got, e.Operation+": "+e.Message)
			if e.Execution != 1 || e.Level != LogLevelInfo {
				t.Errorf("entry %+v", e)
			}
		}
	}
	want := "[call: calling https://api.example.com/?token=*** slow: calling https://api.example.com/?token=***]"
	if fmt.Sprint(got) != want {
		t.Errorf("function logs %v, want %s", got, want)
	}
	for _, e := range c.logs() {
		if strings.Contains(e.Message+e.Error, "s3cr3t-value") {
			t.Errorf("secret in %+v", e)
		}
	}
}

// TestHTTPLogs logs requests without their query, and their responses.
func TestHTTPLogs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()
	c := mustLoad(t, `{"coda": {"logLevel": "debug"}, "operations": {
		"get": {"entrypoint": true, "action": "http.request", "params": {"method": "GET", "url": "`+srv.URL+`/path?key=abc"}}
	}}`)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range c.logs() {
		if e.Type == LogTypeFunction {
			got = append(got, string(e.Level)+" "+e.Message)
		}
	}
	if len(got) != 2 || got[0] != "debug GET "+srv.URL+"/path" || !strings.HasPrefix(got[1], "info GET "+srv.URL+"/path: 200 in ") || !strings.HasSuffix(got[1], ", 5 bytes") {
		t.Errorf("http logs %q", got)
	}
}

// TestThirdPartyLogs logs what a catalog writes to stderr, as it writes it.
func TestThirdPartyLogs(t *testing.T) {
	c := mustLoad(t, `{"operations": {
		"call": {"entrypoint": true, "action": "thirdparty.call", "params": {"command": "sh", "fn": "greet",
			"arguments": ["-c", "cat >/dev/null; echo starting >&2; echo done >&2; echo '{\"result\": 1}'"]}}
	}}`)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range c.logs() {
		if e.Type == LogTypeFunction {
			got = append(got, string(e.Level)+" "+e.Message+" ("+e.Name+")")
		}
	}
	if fmt.Sprint(got) != "[info starting (thirdparty: greet) info done (thirdparty: greet)]" {
		t.Errorf("catalog logs %q", got)
	}
}
