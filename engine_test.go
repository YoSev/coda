package coda

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yosev/coda/pkg/fn"
)

func mustLoad(t *testing.T, workflow string) *Coda {
	t.Helper()
	c, err := New().FromJson(workflow)
	if err != nil {
		t.Fatalf("invalid workflow: %v", err)
	}
	return c
}

// testFnCounter makes the names of functions registered by tests unique:
// the registry is shared and cannot unregister.
var testFnCounter atomic.Int64

func registerTestFn(t *testing.T, handler fn.Handler) string {
	t.Helper()
	name := fmt.Sprintf("test.fn%d", testFnCounter.Add(1))
	if err := Register(name, &fn.FnEntry{Handler: handler, Name: name, Category: fn.FnCategoryUtils}); err != nil {
		t.Fatal(err)
	}
	return name
}

func storeValue(t *testing.T, c *Coda, key string) string {
	t.Helper()
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return string(c.Store[key])
}

// Async operations write logs, stats and the store while sync operations
// resolve variables. Run with -race.
func TestAsyncAndSyncOperationsDoNotRace(t *testing.T) {
	for i := 0; i < 20; i++ {
		c := mustLoad(t, `{"coda": {"logs": true, "stats": true}, "store": {"foo": "bar"}, "operations": {
			"a": {"entrypoint": true, "action": "string.upper", "params": {"value": "x"}, "store": "async1", "async": true, "onSuccess": "b"},
			"b": {"action": "string.upper", "params": {"value": "${store.foo}"}, "store": "r1", "async": true, "onSuccess": "c"},
			"c": {"action": "string.upper", "params": {"value": "${store.foo}"}, "store": "r2", "onSuccess": "d"},
			"d": {"action": "string.upper", "params": {"value": "${store.foo}"}, "store": "r3"}
		}}`)
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Marshal(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunWaitsForAsyncOperations(t *testing.T) {
	c := mustLoad(t, `{"coda": {"stats": true}, "operations": {
		"slow": {"entrypoint": true, "action": "time.sleep", "params": {"value": 100}, "async": true, "onSuccess": "store"},
		"store": {"action": "string.upper", "params": {"value": "done"}, "store": "slowDone", "async": true, "onSuccess": "fast"},
		"fast": {"action": "string.upper", "params": {"value": "fast"}, "store": "fast"}
	}}`)
	start := time.Now()
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Error("Run returned before the async sleep finished")
	}
	if got := storeValue(t, c, "slowDone"); got != `"DONE"` {
		t.Errorf("async result missing after Run: %s", got)
	}
	if s := c.statsSnapshot(); s.OperationsTotal != 3 || s.OperationsSuccessfulTotal != 3 {
		t.Errorf("stats = %+v, want 3 successful operations", s)
	}
}

func TestAsyncFailureDoesNotFailRun(t *testing.T) {
	c := mustLoad(t, `{"operations": {
		"bad": {"entrypoint": true, "action": "file.size", "params": {"source": "/does/not/exist"}, "async": true}
	}}`)
	if err := c.Run(); err != nil {
		t.Fatalf("async failure must only be logged, got %v", err)
	}
	if s := c.statsSnapshot(); s.OperationsFailedTotal != 1 {
		t.Errorf("failed operations = %v, want 1", s.OperationsFailedTotal)
	}
}

func TestEndlessLoopStopsAtMaxSteps(t *testing.T) {
	c := mustLoad(t, `{"coda": {"maxSteps": 50, "stats": true}, "operations": {
		"a": {"entrypoint": true, "action": "os.name", "onSuccess": "b"},
		"b": {"action": "os.name", "onSuccess": "a"}
	}}`)
	err := c.Run()
	if err == nil || !strings.Contains(err.Error(), "maxSteps") {
		t.Fatalf("expected maxSteps error, got %v", err)
	}
	if s := c.statsSnapshot(); s.OperationsTotal != 50 {
		t.Errorf("executed %v operations, want 50", s.OperationsTotal)
	}
}

func TestDefaultMaxStepsAllowsLongLoops(t *testing.T) {
	c := mustLoad(t, `{"store": {"i": 0}, "operations": {
		"inc": {"entrypoint": true, "action": "math.inc", "params": {"value": "${store.i}"}, "store": "i", "onSuccess": "check"},
		"check": {"action": "utils.compare", "params": {"left": "${store.i}", "operator": "lt", "right": 500}, "onSuccess": "inc"}
	}}`)
	err := c.Run()
	if err == nil || !strings.Contains(err.Error(), "comparison failed") {
		t.Fatalf("expected the loop to end with the failed comparison, got %v", err)
	}
	if got := storeValue(t, c, "i"); got != "500" {
		t.Errorf("i = %s, want 500", got)
	}
}

func TestMaxStepsMustBePositive(t *testing.T) {
	if _, err := New().FromJson(`{"coda": {"maxSteps": 0}, "operations": {"a": {"entrypoint": true, "action": "os.name"}}}`); err == nil {
		t.Error("expected maxSteps 0 to be rejected")
	}
}

func TestVariableInterpolation(t *testing.T) {
	cases := map[string]struct{ value, want string }{
		"object as JSON":         {"o=${store.obj}", `"o={\"a\":1,\"b\":[true,null]}"`},
		"array as JSON":          {"a=${store.arr}", `"a=[1,\"two\"]"`},
		"large number":           {"n=${store.big}", `"n=1000000"`},
		"float":                  {"f=${store.float}", `"f=1.5"`},
		"bool":                   {"b=${store.yes}", `"b=true"`},
		"null":                   {"x=${store.null}", `"x="`},
		"missing":                {"x=${store.missing}", `"x="`},
		"string":                 {"Hello ${store.name}!", `"Hello Alice!"`},
		"several":                {"${store.name}/${store.big}", `"Alice/1000000"`},
		"whole value keeps type": {"${store.obj}", `{"a":1,"b":[true,null]}`},
		"whole number":           {"${store.big}", `1000000`},
	}
	for name, tc := range cases {
		value, _ := json.Marshal(tc.value)
		c := mustLoad(t, `{"store": {"obj": {"a": 1, "b": [true, null]}, "arr": [1, "two"], "big": 1000000, "float": 1.5, "yes": true, "null": null, "name": "Alice"},
			"operations": {"a": {"entrypoint": true, "action": "string.resolve", "params": {"value": `+string(value)+`}, "store": "r"}}}`)
		if err := c.Run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := storeValue(t, c, "r"); got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

func TestFilterArgumentEscapes(t *testing.T) {
	cases := map[string]struct{ value, want string }{
		"escaped colon":         {`${store.time | replace:\::-}`, `"12-30-45"`},
		"escaped colon in new":  {`${store.dashed | replace:-:\:}`, `"a:b:c"`},
		"escaped pipe":          {`${store.list | join:\|}`, `"x|y|z"`},
		"escaped brace":         {`${store.list | join:\}}`, `"x}y}z"`},
		"escaped space":         {`${store.list | join:\ }`, `"x y z"`},
		"escaped backslash":     {`${store.list | join:\\}`, `"x\\y\\z"`},
		"unescaped still works": {`${store.dashed | replace:-:+ | upper}`, `"A+B+C"`},
		"split on colon":        {`${store.time | split:\: | join:/}`, `"12/30/45"`},
		"in a longer string":    {`t=${store.time | replace:\::.}`, `"t=12.30.45"`},
		"substring":             {`${store.dashed | substring:0:3}`, `"a-b"`},
	}
	for name, tc := range cases {
		value, _ := json.Marshal(tc.value)
		c := mustLoad(t, `{"store": {"time": "12:30:45", "dashed": "a-b-c", "list": ["x", "y", "z"]},
			"operations": {"a": {"entrypoint": true, "action": "string.resolve", "params": {"value": `+string(value)+`}, "store": "r"}}}`)
		if err := c.Run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := storeValue(t, c, "r"); got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

func TestJsonDecodeFilterAcceptsAnyJSON(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"object": {`{"a":1}`, `{"a":1}`},
		"array":  {`[1,2]`, `[1,2]`},
		"number": {`42`, `42`},
		"string": {`"s"`, `"s"`},
		"bool":   {`true`, `true`},
		"broken": {`{nope`, `"{nope"`},
	}
	for name, tc := range cases {
		in, _ := json.Marshal(tc.in)
		c := mustLoad(t, `{"store": {"raw": `+string(in)+`},
			"operations": {"a": {"entrypoint": true, "action": "string.resolve", "params": {"value": "${store.raw | jsonDecode}"}, "store": "r"}}}`)
		if err := c.Run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := storeValue(t, c, "r"); got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

func TestRunContextCancelStopsRun(t *testing.T) {
	c := mustLoad(t, `{"operations": {
		"sleep": {"entrypoint": true, "action": "time.sleep", "params": {"value": 10000}, "onFail": "after"},
		"after": {"action": "string.upper", "params": {"value": "x"}, "store": "after"}
	}}`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	start := time.Now()
	err := c.RunContext(ctx)
	if time.Since(start) > 2*time.Second {
		t.Fatal("cancel did not stop the run")
	}
	if err == nil || !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("expected a cancellation error, got %v", err)
	}
	if storeValue(t, c, "after") != "" {
		t.Error("no operation may run after the run was canceled")
	}
}

func TestOperationTimeoutFollowsOnFail(t *testing.T) {
	c := mustLoad(t, `{"coda": {"logs": true}, "operations": {
		"slow": {"entrypoint": true, "action": "time.sleep", "params": {"value": 5000}, "timeout": 50, "onFail": "fallback"},
		"fallback": {"action": "string.upper", "params": {"value": "fallback"}, "store": "fallback"}
	}}`)
	start := time.Now()
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("timeout did not stop the operation")
	}
	if got := storeValue(t, c, "fallback"); got != `"FALLBACK"` {
		t.Errorf("onFail not followed: %s", got)
	}
	if entry := findLog(t, c, "slow"); !strings.Contains(entry.Error, "timed out after 50ms") {
		t.Errorf("unexpected error: %q", entry.Error)
	}
}

func TestOperationTimeoutStopsHandlerIgnoringContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	name := registerTestFn(t, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		<-release // ignores ctx
		return nil, nil
	})
	c := mustLoad(t, `{"operations": {"a": {"entrypoint": true, "action": "`+name+`", "timeout": 50}}}`)
	start := time.Now()
	err := c.Run()
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("timeout did not abandon the handler")
	}
}

func TestRetrySucceedsEventually(t *testing.T) {
	var calls atomic.Int64
	name := registerTestFn(t, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		if calls.Add(1) < 3 {
			return nil, errors.New("not yet")
		}
		return json.RawMessage(`"ok"`), nil
	})
	c := mustLoad(t, `{"coda": {"logs": true, "stats": true}, "operations": {
		"a": {"entrypoint": true, "action": "`+name+`", "retry": {"max": 5, "delay": 10}, "store": "r"}
	}}`)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls = %d, want 3", calls.Load())
	}
	if got := storeValue(t, c, "r"); got != `"ok"` {
		t.Errorf("result = %s", got)
	}
	if entry := findLog(t, c, "a"); entry.Attempts != 3 || entry.Outcome != "" {
		t.Errorf("log entry = %+v, want 3 successful attempts", entry)
	}
	if s := c.statsSnapshot(); s.OperationsRetriedTotal != 2 || s.OperationsTotal != 1 || s.OperationsSuccessfulTotal != 1 {
		t.Errorf("stats = %+v", s)
	}
}

func TestRetryGivesUpWithBackoff(t *testing.T) {
	var calls atomic.Int64
	name := registerTestFn(t, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		return nil, errors.New("always")
	})
	c := mustLoad(t, `{"operations": {
		"a": {"entrypoint": true, "action": "`+name+`", "retry": {"max": 2, "delay": 20, "backoff": 3}}
	}}`)
	start := time.Now()
	err := c.Run()
	if err == nil || !strings.Contains(err.Error(), "always") {
		t.Fatalf("expected the last error, got %v", err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls = %d, want 3", calls.Load())
	}
	if elapsed := time.Since(start); elapsed < 80*time.Millisecond { // 20ms + 60ms
		t.Errorf("backoff not applied, run took %s", elapsed)
	}
}

func TestRetryWaitIsCanceled(t *testing.T) {
	name := registerTestFn(t, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("fail")
	})
	c := mustLoad(t, `{"operations": {"a": {"entrypoint": true, "action": "`+name+`", "retry": {"max": 3, "delay": 10000}}}}`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.RunContext(ctx); err == nil {
		t.Fatal("expected an error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("retry delay ignored the cancellation")
	}
}

func TestRetrySchema(t *testing.T) {
	valid := `{"a": {"action": "os.name", "timeout": 100, "retry": {"max": 2, "delay": 10, "backoff": 1.5}}}`
	if err := validate(valid); err != nil {
		t.Errorf("expected valid, got %v", err)
	}
	for name, ops := range map[string]string{
		"negative timeout": `{"a": {"action": "os.name", "timeout": -1}}`,
		"missing max":      `{"a": {"action": "os.name", "retry": {"delay": 10}}}`,
		"unknown field":    `{"a": {"action": "os.name", "retry": {"max": 1, "jitter": true}}}`,
		"backoff below 1":  `{"a": {"action": "os.name", "retry": {"max": 1, "backoff": 0.5}}}`,
	} {
		if err := validate(ops); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestRegisterCustomFunction(t *testing.T) {
	err := Register("test.greet", &fn.FnEntry{
		Name:        "Greet",
		Description: "Greets someone",
		Category:    fn.FnCategoryString,
		Parameters:  []fn.FnParameter{{Name: "name", Mandatory: true}},
		Handler: func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			var p struct{ Name string }
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			return json.Marshal("Hello, " + p.Name)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(New().Schema(), `"test.greet"`) {
		t.Error("schema does not contain the registered function")
	}
	if _, err := New().FromJson(`{"operations": {"a": {"entrypoint": true, "action": "test.greet", "params": {}}}}`); err == nil {
		t.Error("schema must enforce the mandatory parameter")
	}

	c := mustLoad(t, `{"store": {"who": "Bob"}, "operations": {"a": {"entrypoint": true, "action": "test.greet", "params": {"name": "${store.who}"}, "store": "r"}}}`)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if got := storeValue(t, c, "r"); got != `"Hello, Bob"` {
		t.Errorf("result = %s", got)
	}
}

func TestRegisterEnvHandler(t *testing.T) {
	err := Register("test.secretLength", &fn.FnEntry{
		Category: fn.FnCategoryUtils,
		EnvHandler: func(ctx context.Context, env *fn.FnEnv, params json.RawMessage) (json.RawMessage, error) {
			var token string
			if err := json.Unmarshal(env.Secrets["token"], &token); err != nil {
				return nil, err
			}
			return json.Marshal(len(token))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := mustLoad(t, `{"secrets": {"token": "abcdef"}, "operations": {"a": {"entrypoint": true, "action": "test.secretLength", "store": "len"}}}`)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if got := storeValue(t, c, "len"); got != "6" {
		t.Errorf("len = %s", got)
	}
}

func TestRegisterRejectsInvalidEntries(t *testing.T) {
	handler := func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) { return nil, nil }
	envHandler := func(ctx context.Context, env *fn.FnEnv, params json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	}
	cases := map[string]struct {
		name  string
		entry *fn.FnEntry
	}{
		"empty name":    {"", &fn.FnEntry{Handler: handler}},
		"nil entry":     {"test.nil", nil},
		"no handler":    {"test.none", &fn.FnEntry{}},
		"both handlers": {"test.both", &fn.FnEntry{Handler: handler, EnvHandler: envHandler}},
		"duplicate":     {"string.upper", &fn.FnEntry{Handler: handler}},
	}
	for name, tc := range cases {
		if err := Register(tc.name, tc.entry); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestFromYamlValidatesSchema(t *testing.T) {
	if _, err := New().FromYaml("operations:\n  a:\n    entrypoint: true\n    action: does.not.exist\n"); err == nil || !strings.Contains(err.Error(), "action") {
		t.Errorf("expected a schema error, got %v", err)
	}

	c, err := New().FromYaml("store:\n  name: world\noperations:\n  a:\n    entrypoint: true\n    action: string.upper\n    params:\n      value: hello ${store.name}\n    store: greeting\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	out, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "greeting: HELLO WORLD") {
		t.Errorf("unexpected YAML output:\n%s", out)
	}
}

func TestBlacklistHTTPCategory(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	workflow := `{"operations": {"a": {"entrypoint": true, "action": "http.request", "params": {"url": "` + server.URL + `", "method": "GET"}}}}`

	c := mustLoad(t, workflow)
	c.Blacklist(fn.FnCategoryHTTP)
	if err := c.Run(); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("blacklisting HTTP must disable http.request, got %v", err)
	}

	c = mustLoad(t, workflow)
	c.Blacklist(fn.FnCategoryAI)
	if err := c.Run(); err != nil {
		t.Errorf("blacklisting AI must not affect http.request, got %v", err)
	}
}
