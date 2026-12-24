package fn

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHttpFunctionsHaveHTTPCategory(t *testing.T) {
	for _, name := range []string{"http.request", "http.multipart"} {
		entry, _ := testFns.Get(name)
		if entry.Category != FnCategoryHTTP {
			t.Errorf("%s has category %q, want %q", name, entry.Category, FnCategoryHTTP)
		}
	}
}

func TestGetFnsReturnsACopy(t *testing.T) {
	fns := testFns.GetFns()
	delete(fns, "string.upper")
	if _, ok := testFns.Get("string.upper"); !ok {
		t.Error("modifying the result of GetFns must not change the registry")
	}
}

func TestFileDeleteReportsErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, context.Background(), "file.delete", map[string]string{"source": file}); err != nil {
		t.Fatalf("deleting an existing file failed: %v", err)
	}
	if _, err := call(t, context.Background(), "file.delete", map[string]string{"source": file}); err == nil {
		t.Error("deleting a missing file must fail")
	}
}

func TestOsExecReportsExitCodeAndOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	raw, err := call(t, context.Background(), "os.exec", map[string]any{"command": "sh", "arguments": []string{"-c", "echo out; echo err >&2"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"stdout":"out","stderr":"err","code":0}` {
		t.Errorf("result = %s", raw)
	}

	_, err = call(t, context.Background(), "os.exec", map[string]any{"command": "sh", "arguments": []string{"-c", "echo broken >&2; exit 3"}})
	if err == nil || !strings.Contains(err.Error(), "code 3") || !strings.Contains(err.Error(), "broken") {
		t.Errorf("expected exit code and stderr in the error, got %v", err)
	}
}

func TestOsExecStopsOnCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sleep")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := call(t, ctx, "os.exec", map[string]any{"command": "sleep", "arguments": []string{"10"}})
	if err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("expected a stop error, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("command was not killed")
	}
}

func TestTimeSleepStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := call(t, ctx, "time.sleep", map[string]int{"value": 10000}); err == nil {
		t.Error("expected a cancellation error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("sleep ignored the context")
	}
}

func TestJsonEncodeReturnsJSONString(t *testing.T) {
	raw, err := call(t, context.Background(), "json.encode", map[string]any{"value": map[string]int{"a": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `"{\"a\":1}"` {
		t.Errorf("result = %s, want the JSON text as a string", raw)
	}
}

func TestBase64RoundTrip(t *testing.T) {
	encoded, err := call(t, context.Background(), "hash.base64.encode", map[string]string{"value": "hello world"})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `"aGVsbG8gd29ybGQ="` {
		t.Errorf("encode = %s", encoded)
	}
	decoded, err := call(t, context.Background(), "hash.base64.decode", map[string]string{"value": "aGVsbG8gd29ybGQ="})
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded) != `"hello world"` {
		t.Errorf("decode = %s, want the decoded text", decoded)
	}
	if _, err := call(t, context.Background(), "hash.base64.decode", map[string]string{"value": "not base64!"}); err == nil {
		t.Error("expected an error for invalid input")
	}
}

// TestRedactNested masks the values inside object and array secrets, at any depth, besides
// their JSON text; short values stay.
func TestRedactNested(t *testing.T) {
	secrets := map[string]json.RawMessage{
		"session": json.RawMessage(`{"cookie":"sid-12345","hosts":["host-a.example",{"deep":"deep-value"}],"n":4711,"on":true}`),
		"plain":   json.RawMessage(`"s3cret"`),
		"short":   json.RawMessage(`{"x":"abc"}`),
	}
	in := `cookie sid-12345 for host-a.example (deep-value) n=4711 abc s3cret {"cookie":"sid-12345"}`
	got := Redact(in, secrets)
	if want := `cookie *** for *** (***) n=*** abc *** {"cookie":"***"}`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// TestMemorySecretStore keeps values until their ttl, or DefaultTTL, expires.
func TestMemorySecretStore(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	s := NewMemorySecretStore()
	s.now = func() time.Time { return now }
	s.DefaultTTL = time.Minute
	if err := s.Set(ctx, "a", json.RawMessage(`{"x":[1]}`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, "b", json.RawMessage(`1`), 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, "c", json.RawMessage(`null`), 0); err == nil {
		t.Error("null accepted")
	}
	now = now.Add(2 * time.Minute)
	if v, err := s.Get(ctx, "a"); err != nil || string(v) != `{"x":[1]}` {
		t.Errorf("a: %s %v", v, err)
	}
	if _, err := s.Get(ctx, "b"); !errors.Is(err, ErrSecretNotFound) {
		t.Errorf("b should have expired with the default ttl: %v", err)
	}
	now = now.Add(time.Hour)
	if ok, _ := s.Delete(ctx, "a"); ok {
		t.Error("deleted an expired value")
	}
}
