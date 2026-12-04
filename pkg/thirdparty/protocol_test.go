package thirdparty

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func catalog(t *testing.T) Command {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	path, err := filepath.Abs("../../_test/thirdparty/catalog.sh")
	if err != nil {
		t.Fatal(err)
	}
	return Command{Path: "bash", Arguments: []string{path}, Timeout: 5 * time.Second}
}

func call(t *testing.T, c Command, req *Request) (string, error) {
	t.Helper()
	res, err := Call(context.Background(), c, req)
	return string(res), err
}

func TestCallResult(t *testing.T) {
	res, err := call(t, catalog(t), &Request{Fn: "greet", Args: json.RawMessage(`{"name":"Alice"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if res != `{"greeting":"Hello, Alice!"}` {
		t.Fatalf("unexpected result: %s", res)
	}
}

func TestCallDefaultsArgsToEmptyObject(t *testing.T) {
	res, err := call(t, catalog(t), &Request{Fn: "echo"})
	if err != nil {
		t.Fatal(err)
	}
	if res != `{}` {
		t.Fatalf("unexpected result: %s", res)
	}
}

func TestCallErrorResponse(t *testing.T) {
	_, err := call(t, catalog(t), &Request{Fn: "fail"})
	if err == nil || !strings.Contains(err.Error(), "this function always fails") {
		t.Fatalf("expected protocol error, got %v", err)
	}
}

func TestCallNonZeroExitIncludesStderr(t *testing.T) {
	_, err := call(t, catalog(t), &Request{Fn: "crash"})
	if err == nil || !strings.Contains(err.Error(), "exited with code 3") || !strings.Contains(err.Error(), "something went badly wrong") {
		t.Fatalf("expected exit error with stderr, got %v", err)
	}
}

func TestCallTimeout(t *testing.T) {
	c := catalog(t)
	c.Timeout = 300 * time.Millisecond
	start := time.Now()
	_, err := call(t, c, &Request{Fn: "sleep", Args: json.RawMessage(`{"seconds":10}`)})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
	// the sleep child of bash must be killed too, otherwise Run waits for it
	if since := time.Since(start); since > 3*time.Second {
		t.Fatalf("timeout took too long: %s", since)
	}
}

func TestCallStoreAndSecretsOnlyWhenSent(t *testing.T) {
	c := catalog(t)

	res, err := call(t, c, &Request{Fn: "storeKeys"})
	if err != nil || res != `[]` {
		t.Fatalf("store not sent: expected [], got %s (%v)", res, err)
	}
	res, err = call(t, c, &Request{Fn: "storeKeys", Store: json.RawMessage(`{"a":1,"b":2}`)})
	if err != nil || res != `["a","b"]` {
		t.Fatalf("store sent: expected [\"a\",\"b\"], got %s (%v)", res, err)
	}

	args := json.RawMessage(`{"key":"token"}`)
	res, err = call(t, c, &Request{Fn: "hasSecret", Args: args})
	if err != nil || res != `false` {
		t.Fatalf("secrets not sent: expected false, got %s (%v)", res, err)
	}
	res, err = call(t, c, &Request{Fn: "hasSecret", Args: args, Secrets: json.RawMessage(`{"token":"x"}`)})
	if err != nil || res != `true` {
		t.Fatalf("secrets sent: expected true, got %s (%v)", res, err)
	}
}

func TestCallUnknownCommand(t *testing.T) {
	_, err := call(t, Command{Path: "/does/not/exist"}, &Request{Fn: "x"})
	if err == nil || !strings.Contains(err.Error(), "failed to run") {
		t.Fatalf("expected start error, got %v", err)
	}
}

func TestParseResponse(t *testing.T) {
	cases := []struct {
		out     string
		result  string
		errPart string
	}{
		{out: `{"result":{"a":1}}`, result: `{"a":1}`},
		{out: "  {\"result\":null}\n", result: `null`},
		{out: `{"result":1,"error":null}`, result: `1`},
		{out: `{"error":"boom"}`, errPart: "boom"},
		{out: `{"error":{"code":7}}`, errPart: `{"code":7}`},
		{out: ``, errPart: "no response"},
		{out: `hello`, errPart: "invalid JSON"},
		{out: `{"foo":1}`, errPart: "neither"},
	}
	for _, tc := range cases {
		res, err := parseResponse([]byte(tc.out), "test")
		if tc.errPart != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errPart) {
				t.Errorf("%q: expected error containing %q, got %v", tc.out, tc.errPart, err)
			}
			continue
		}
		if err != nil || string(res) != tc.result {
			t.Errorf("%q: expected %s, got %s (%v)", tc.out, tc.result, res, err)
		}
	}
}

func TestCappedBuffer(t *testing.T) {
	b := &cappedBuffer{max: 4}
	b.Write([]byte("ab"))
	b.Write([]byte("cdef"))
	if b.String() != "abcd" || !b.overflow {
		t.Fatalf("got %q overflow=%v", b.String(), b.overflow)
	}
}
