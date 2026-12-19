package fn

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var testFns = New("test")

// call runs a registered function with params given as a Go value.
func call(t *testing.T, ctx context.Context, name string, params any) (json.RawMessage, error) {
	t.Helper()
	entry, ok := testFns.Get(name)
	if !ok {
		t.Fatalf("function %s not registered", name)
	}
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return entry.Handler(ctx, b)
}

type httpResponse struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers"`
	Body    json.RawMessage     `json:"body"`
}

func decodeHttpResponse(t *testing.T, raw json.RawMessage) httpResponse {
	t.Helper()
	var r httpResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("invalid result %s: %v", raw, err)
	}
	return r
}

func TestHttpRequestSendsAndDecodesJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]any{
			"method":    r.Method,
			"body":      json.RawMessage(body),
			"userAgent": r.UserAgent(),
			"custom":    r.Header.Get("X-Custom"),
		})
	}))
	defer server.Close()

	raw, err := call(t, context.Background(), "http.request", map[string]any{
		"url": server.URL, "method": "post", "headers": map[string]string{"X-Custom": "yes"}, "body": map[string]int{"a": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := decodeHttpResponse(t, raw)
	var body struct {
		Method, UserAgent, Custom string
		Body                      map[string]int
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("body was not decoded as JSON despite the charset parameter: %s", r.Body)
	}
	if r.Status != 200 || body.Method != "POST" || body.Body["a"] != 1 || body.Custom != "yes" || body.UserAgent != "coda/test" {
		t.Errorf("unexpected response: %+v %+v", r, body)
	}
}

func TestHttpRequestKeepsCustomUserAgent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.UserAgent())
	}))
	defer server.Close()

	raw, err := call(t, context.Background(), "http.request", map[string]any{
		"url": server.URL, "method": "GET", "headers": map[string]string{"User-Agent": "mine"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := decodeHttpResponse(t, raw); string(r.Body) != `"mine"` {
		t.Errorf("body = %s, want the custom user agent", r.Body)
	}
}

func TestHttpRequestJSONContentTypes(t *testing.T) {
	cases := map[string]struct {
		contentType, body, want string
	}{
		"plain json":       {"application/json", `{"a":1}`, `{"a":1}`},
		"json with params": {"application/json; charset=utf-8", `[1,2]`, `[1,2]`},
		"problem+json":     {"application/problem+json", `{"title":"x"}`, `{"title":"x"}`},
		"text":             {"text/plain", `{"a":1}`, `"{\"a\":1}"`},
		"invalid json":     {"application/json", `{nope`, `"{nope"`},
	}
	for name, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.contentType)
			io.WriteString(w, tc.body)
		}))
		raw, err := call(t, context.Background(), "http.request", map[string]any{"url": server.URL, "method": "GET"})
		server.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r := decodeHttpResponse(t, raw); string(r.Body) != tc.want {
			t.Errorf("%s: body = %s, want %s", name, r.Body, tc.want)
		}
	}
}

func TestHttpRequestFailsOnErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nothing here", http.StatusNotFound)
	}))
	defer server.Close()

	_, err := call(t, context.Background(), "http.request", map[string]any{"url": server.URL, "method": "GET"})
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "nothing here") {
		t.Errorf("expected a 404 error with the body, got %v", err)
	}
}

func TestHttpRequestTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	start := time.Now()
	_, err := call(t, context.Background(), "http.request", map[string]any{"url": server.URL, "method": "GET", "timeout": 50})
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("timeout param was not applied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := call(t, ctx, "http.request", map[string]any{"url": server.URL, "method": "GET"}); err == nil {
		t.Fatal("expected a cancellation error")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("context was not applied")
	}
}

func TestHttpRequestRejectsUnsupportedMethod(t *testing.T) {
	if _, err := call(t, context.Background(), "http.request", map[string]any{"url": "http://localhost", "method": "BREW"}); err == nil {
		t.Error("expected an error")
	}
}

func TestHttpMultipartSendsFieldsAndFiles(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("upload")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		content, _ := io.ReadAll(file)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"method": r.Method, "field": r.FormValue("name"), "file": string(content), "userAgent": r.UserAgent(),
		})
	}))
	defer server.Close()

	raw, err := call(t, context.Background(), "http.multipart", map[string]any{
		"url": server.URL, "method": "PUT",
		"body": map[string]string{"name": "Alice", "upload": "data:text/plain;base64,aGVsbG8="},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	if err := json.Unmarshal(decodeHttpResponse(t, raw).Body, &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"method": "PUT", "field": "Alice", "file": "hello", "userAgent": "coda/test"}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %q, want %q", k, body[k], v)
		}
	}
}

func TestHttpMultipartRejectsNonStringFields(t *testing.T) {
	_, err := call(t, context.Background(), "http.multipart", map[string]any{
		"url": "http://localhost", "method": "POST", "body": map[string]any{"n": 1},
	})
	if err == nil || !strings.Contains(err.Error(), "field n") {
		t.Errorf("expected an error naming the field, got %v", err)
	}
}

func TestHttpMultipartFailsOnErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer server.Close()

	_, err := call(t, context.Background(), "http.multipart", map[string]any{
		"url": server.URL, "method": "POST", "body": map[string]string{"a": "b"},
	})
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("expected a 403 error, got %v", err)
	}
}

func TestHttpInsecureAcceptsSelfSignedCertificates(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer server.Close()

	cases := map[string]map[string]any{
		"http.request":   {"url": server.URL, "method": "GET"},
		"http.multipart": {"url": server.URL, "method": "POST", "body": map[string]string{"a": "b"}},
	}
	for name, params := range cases {
		if _, err := call(t, context.Background(), name, params); err == nil {
			t.Errorf("%s: expected a certificate error without insecure", name)
		}
		params["insecure"] = true
		raw, err := call(t, context.Background(), name, params)
		if err != nil {
			t.Fatalf("%s: insecure request failed: %v", name, err)
		}
		if r := decodeHttpResponse(t, raw); r.Status != 200 || string(r.Body) != `"ok"` {
			t.Errorf("%s: unexpected response %+v", name, r)
		}
	}
}
