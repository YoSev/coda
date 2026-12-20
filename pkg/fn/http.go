package fn

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-resty/resty/v2"
	"github.com/yosev/coda/internal/utils"
)

// defaultHttpTimeout applies when an HTTP function's "timeout" param is not set.
const defaultHttpTimeout = 60 * time.Second

type fnHttp struct {
	*Fn
	category FnCategory
	// shared clients reuse connections; timeouts are set per request. The insecure
	// variants skip TLS certificate verification and serve requests with "insecure" set.
	resty          *resty.Client
	insecureResty  *resty.Client
	client         *http.Client
	insecureClient *http.Client
}

func (f *fnHttp) init(fn *Fn) {
	f.Fn = fn
	f.resty = resty.New()
	f.insecureResty = resty.New().SetTLSClientConfig(insecureTLSConfig())
	f.client = &http.Client{}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = insecureTLSConfig()
	f.insecureClient = &http.Client{Transport: transport}

	fn.register("http.request", &FnEntry{
		Handler:     f.httpReq,
		Name:        "HTTP Request",
		Description: "Performs an HTTP request",
		Category:    f.category,
		Parameters: []FnParameter{
			{Name: "url", Description: "The url to query", Mandatory: true},
			{Name: "method", Description: "The HTTP method to use", Enum: []string{"GET", "POST", "PUT", "PATCH", "DELETE"}, Mandatory: true},
			{Name: "headers", Description: "The Headers to use", Type: "object", Mandatory: false},
			{Name: "body", Description: "The Body to use", Type: "any", Mandatory: false},
			{Name: "timeout", Description: "Timeout in milliseconds (default 60000)", Type: "integer", Mandatory: false},
			{Name: "insecure", Description: "Accept invalid TLS certificates (self-signed, expired, wrong host)", Type: "boolean", Mandatory: false},
		},
	})

	fn.register("http.multipart", &FnEntry{
		Handler:     f.httpMultipart,
		Name:        "HTTP Multipart",
		Description: "Performs a multipart/form-data HTTP request with automatic file handling",
		Category:    f.category,
		Parameters: []FnParameter{
			{Name: "url", Description: "The URL to query", Mandatory: true},
			{Name: "method", Description: "HTTP method to use", Enum: []string{"POST", "PUT", "PATCH"}, Mandatory: true},
			{Name: "headers", Description: "Custom headers", Type: "object", Mandatory: false},
			{Name: "body", Description: "Fields and files for multipart: strings are fields, data URLs (data:…;base64,…) are files", Type: "object", Mandatory: true},
			{Name: "timeout", Description: "Timeout in milliseconds (default 60000)", Type: "integer", Mandatory: false},
			{Name: "insecure", Description: "Accept invalid TLS certificates (self-signed, expired, wrong host)", Type: "boolean", Mandatory: false},
		},
	})
}

type HttpReqParams struct {
	Url      string            `json:"url" yaml:"url"`
	Method   string            `json:"method" yaml:"method"`
	Headers  map[string]string `json:"headers" yaml:"headers"`
	Body     any               `json:"body" yaml:"body"`
	Timeout  int               `json:"timeout" yaml:"timeout"`
	Insecure bool              `json:"insecure" yaml:"insecure"`
}

// insecureTLSConfig skips certificate verification, for the "insecure" param.
func insecureTLSConfig() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in per request
}

// withHttpTimeout derives the request context from the operation's context
// and the "timeout" param in milliseconds.
func withHttpTimeout(ctx context.Context, ms int) (context.Context, context.CancelFunc, error) {
	if ms < 0 {
		return nil, nil, fmt.Errorf("timeout must not be negative")
	}
	timeout := defaultHttpTimeout
	if ms > 0 {
		timeout = time.Duration(ms) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	return ctx, cancel, nil
}

// isJSONContentType accepts application/json, with or without parameters
// such as charset, and structured types such as application/problem+json.
func isJSONContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// requestTarget is the URL of a request for the logs, without its query and fragment, which
// often hold tokens.
func requestTarget(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(invalid url)"
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u.String()
}

// logRequest logs a request that is about to be sent and returns a function logging its
// response (or error).
func logRequest(ctx context.Context, method, rawURL string) func(status int, size int, err error) {
	target := requestTarget(rawURL)
	Logf(ctx, LogDebug, "%s %s", method, target)
	start := time.Now()
	return func(status, size int, err error) {
		took := time.Since(start).Round(time.Millisecond)
		switch {
		case err != nil:
			Logf(ctx, LogWarn, "%s %s: no response after %s", method, target, took)
		case status >= 400:
			Logf(ctx, LogWarn, "%s %s: %d in %s, %d bytes", method, target, status, took, size)
		default:
			Logf(ctx, LogInfo, "%s %s: %d in %s, %d bytes", method, target, status, took, size)
		}
	}
}

// httpResult builds the result of an HTTP function. JSON bodies are decoded,
// text bodies are returned as strings and binary bodies (not valid UTF-8,
// e.g. images) as data URLs, since a JSON string would corrupt their bytes.
func httpResult(status int, header http.Header, body []byte) (json.RawMessage, error) {
	contentType := header.Get("Content-Type")
	binary := !utf8.Valid(body)
	result := map[string]any{
		"status":  status,
		"headers": header,
		"body":    string(body),
	}
	switch {
	case binary:
		result["body"] = dataURL(contentType, body)
	case isJSONContentType(contentType) && json.Valid(body):
		result["body"] = json.RawMessage(body)
	}
	if status >= 400 {
		if binary {
			return nil, fmt.Errorf("HTTP request failed with status %d: %d bytes of binary data", status, len(body))
		}
		return nil, fmt.Errorf("HTTP request failed with status %d: %s", status, string(body))
	}
	return utils.ReturnRaw(result), nil
}

// dataURL encodes data as a data URL of the media type of contentType,
// without its parameters, or application/octet-stream if it has none.
func dataURL(contentType string, data []byte) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		mediaType = "application/octet-stream"
	}
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func (f *fnHttp) userAgent() string {
	return fmt.Sprintf("coda/%s", f.version)
}

func (f *fnHttp) httpReq(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.HandleJSON(j, func(params *HttpReqParams) (json.RawMessage, error) {
		ctx, cancel, err := withHttpTimeout(ctx, params.Timeout)
		if err != nil {
			return nil, err
		}
		defer cancel()

		method := strings.ToUpper(params.Method)
		switch method {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		default:
			return nil, fmt.Errorf("unsupported HTTP method: %s", params.Method)
		}

		client := f.resty
		if params.Insecure {
			client = f.insecureResty
		}
		request := client.R().SetContext(ctx).SetHeaders(params.Headers)
		if params.Body != nil {
			request.SetBody(params.Body)
		}
		if _, ok := params.Headers["User-Agent"]; !ok {
			request.SetHeader("User-Agent", f.userAgent())
		}

		logResponse := logRequest(ctx, method, params.Url)
		response, err := request.Execute(method, params.Url)
		if err != nil {
			logResponse(0, 0, err)
			return nil, fmt.Errorf("error making HTTP request: %w", err)
		}
		logResponse(response.StatusCode(), len(response.Body()), nil)
		return httpResult(response.StatusCode(), response.Header(), response.Body())
	})
}

type MultipartParams struct {
	Url      string            `json:"url" yaml:"url"`
	Method   string            `json:"method" yaml:"method"`
	Headers  map[string]string `json:"headers" yaml:"headers"`
	Body     map[string]any    `json:"body" yaml:"body"` // key = field name, value = string or data URL (data:…;base64,…)
	Timeout  int               `json:"timeout" yaml:"timeout"`
	Insecure bool              `json:"insecure" yaml:"insecure"`
}

func (f *fnHttp) httpMultipart(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.HandleJSON(j, func(params *MultipartParams) (json.RawMessage, error) {
		ctx, cancel, err := withHttpTimeout(ctx, params.Timeout)
		if err != nil {
			return nil, err
		}
		defer cancel()

		var bodyBuf bytes.Buffer
		writer := multipart.NewWriter(&bodyBuf)

		// Build multipart body
		for key, val := range params.Body {
			v, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("unsupported value type for field %s: expected a string or a data URL", key)
			}
			if strings.HasPrefix(v, "data:") && strings.Contains(v, "base64,") {
				// Base64 data URL, decode and write as file
				parts := strings.SplitN(v, "base64,", 2)
				b, err := base64.StdEncoding.DecodeString(parts[1])
				if err != nil {
					return nil, fmt.Errorf("failed to decode base64 for field %s: %w", key, err)
				}
				part, err := writer.CreateFormFile(key, key)
				if err != nil {
					return nil, err
				}
				if _, err := part.Write(b); err != nil {
					return nil, err
				}
			} else if err := writer.WriteField(key, v); err != nil {
				return nil, err
			}
		}
		if err := writer.Close(); err != nil { // finalize boundary
			return nil, err
		}

		req, err := http.NewRequestWithContext(ctx, strings.ToUpper(params.Method), params.Url, &bodyBuf)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", writer.FormDataContentType())
		for k, v := range params.Headers {
			req.Header.Set(k, v)
		}
		if _, ok := params.Headers["User-Agent"]; !ok {
			req.Header.Set("User-Agent", f.userAgent())
		}

		logResponse := logRequest(ctx, req.Method, params.Url)
		client := f.client
		if params.Insecure {
			client = f.insecureClient
		}
		resp, err := client.Do(req)
		if err != nil {
			logResponse(0, 0, err)
			return nil, err
		}
		defer resp.Body.Close()

		bodyBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			logResponse(0, 0, err)
			return nil, err
		}
		logResponse(resp.StatusCode, len(bodyBytes), nil)
		return httpResult(resp.StatusCode, resp.Header, bodyBytes)
	})
}
