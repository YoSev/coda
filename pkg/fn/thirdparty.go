package fn

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yosev/coda/pkg/thirdparty"
)

type fnThirdParty struct {
	category FnCategory
}

func (f *fnThirdParty) init(fn *Fn) {
	fn.register("thirdparty.call", &FnEntry{
		EnvHandler:  f.call,
		LogName:     f.logName,
		Name:        "Call Third-Party Function",
		Description: "Calls a function of an external program using the coda third-party protocol (JSON over stdin/stdout)",
		Category:    f.category,
		Parameters: []FnParameter{
			{Name: "command", Description: "The program to start", Mandatory: true},
			{Name: "arguments", Description: "Arguments for the program", Type: "array"},
			{Name: "fn", Description: "The function of the program to call", Mandatory: true},
			{Name: "args", Description: "Arguments passed to the function", Type: "object"},
			{Name: "sendStore", Description: "Send a snapshot of the store to the program", Type: "boolean"},
			{Name: "sendSecrets", Description: "Send the secrets to the program", Type: "boolean"},
			{Name: "timeout", Description: "Timeout in milliseconds (default 60000)", Type: "integer"},
			{Name: "workdir", Description: "Working directory of the program"},
		},
	})
}

type thirdPartyParams struct {
	Command     string          `json:"command"`
	Arguments   []string        `json:"arguments"`
	Fn          string          `json:"fn"`
	Args        json.RawMessage `json:"args"`
	SendStore   bool            `json:"sendStore"`
	SendSecrets bool            `json:"sendSecrets"`
	Timeout     int             `json:"timeout"`
	Workdir     string          `json:"workdir"`
}

func (f *fnThirdParty) call(ctx context.Context, env *FnEnv, j json.RawMessage) (json.RawMessage, error) {
	var params thirdPartyParams
	if err := json.Unmarshal(j, &params); err != nil {
		return nil, errors.New("failed to unmarshal parameters, invalid parameters: " + err.Error())
	}
	if params.Timeout < 0 {
		return nil, errors.New("timeout must not be negative")
	}

	req := &thirdparty.Request{Fn: params.Fn, Args: params.Args}
	if params.SendStore {
		b, err := json.Marshal(nonNil(env.Store))
		if err != nil {
			return nil, errors.New("failed to encode store: " + err.Error())
		}
		req.Store = b
	}
	if params.SendSecrets {
		b, err := json.Marshal(nonNil(env.Secrets))
		if err != nil {
			return nil, errors.New("failed to encode secrets: " + err.Error())
		}
		req.Secrets = b
	}

	result, err := thirdparty.Call(ctx, thirdparty.Command{
		Path:      params.Command,
		Arguments: params.Arguments,
		Dir:       params.Workdir,
		Timeout:   time.Duration(params.Timeout) * time.Millisecond,
		// stderr is where the program logs, by the protocol
		Log: NewLineWriter(ctx, LogInfo, ""),
	}, req)
	if err != nil {
		// error messages contain the program's stderr: never let secrets leak into coda's logs
		return nil, errors.New(RedactConfidential(err.Error(), env.Secrets, env.PlaintextSecrets))
	}
	return result, nil
}

// logName names the call after the third-party function, e.g. "thirdparty: greet".
func (f *fnThirdParty) logName(j json.RawMessage) string {
	var params struct {
		Fn string `json:"fn"`
	}
	if json.Unmarshal(j, &params) != nil || params.Fn == "" {
		return ""
	}
	return "thirdparty: " + params.Fn
}

func nonNil(m map[string]json.RawMessage) map[string]json.RawMessage {
	if m == nil {
		return map[string]json.RawMessage{}
	}
	return m
}

// minRedactLen keeps very short secret values (e.g. "1", "on") from mangling
// every message they happen to appear in.
const minRedactLen = 4

// Redact replaces every secret value found in s with "***": strings, the JSON text of
// numbers and booleans, and of objects and arrays both their JSON text and every value in
// them, at any depth (e.g. secrets.session.cookie). Values shorter than 4 characters are
// left alone: they would mangle unrelated text.
func Redact(s string, secrets map[string]json.RawMessage) string {
	return RedactConfidential(s, secrets, nil)
}

// RedactConfidential is Redact without the plaintext secrets: those at the paths in
// plaintext (e.g. "coda.region") or under them are not confidential and stay as they are.
func RedactConfidential(s string, secrets map[string]json.RawMessage, plaintext []string) string {
	values := make([]string, 0, len(secrets))
	for key, raw := range secrets {
		var v any
		if json.Unmarshal(raw, &v) != nil {
			if text := strings.TrimSpace(string(raw)); len(text) >= minRedactLen && !IsPlaintextPath(key, plaintext) {
				values = append(values, text)
			}
			continue
		}
		values, _ = appendConfidential(values, key, v, plaintext)
	}
	// longest first, so a secret containing another one is replaced as a whole
	sort.Slice(values, func(i, k int) bool { return len(values[i]) > len(values[k]) })
	for _, v := range values {
		s = strings.ReplaceAll(s, v, "***")
	}
	return s
}

// IsPlaintextPath reports whether the secret at path (dot-separated, e.g. "coda.region") is
// one of plaintext or lies under one of them.
func IsPlaintextPath(path string, plaintext []string) bool {
	for _, p := range plaintext {
		if path == p || strings.HasPrefix(path, p+".") {
			return true
		}
	}
	return false
}

// hasPlaintextUnder reports whether a path under path is plaintext.
func hasPlaintextUnder(path string, plaintext []string) bool {
	for _, p := range plaintext {
		if strings.HasPrefix(p, path+".") {
			return true
		}
	}
	return false
}

// appendConfidential appends the texts to redact of the secret v at path, see Redact; it
// reports whether it is confidential as a whole (nothing in it is plaintext).
func appendConfidential(values []string, path string, v any, plaintext []string) ([]string, bool) {
	if IsPlaintextPath(path, plaintext) {
		return values, false
	}
	add := func(text string) {
		if len(text) >= minRedactLen {
			values = append(values, text)
		}
	}
	whole := !hasPlaintextUnder(path, plaintext)
	switch t := v.(type) {
	case nil:
	case string:
		add(t)
	case map[string]any:
		for key, item := range t {
			values, _ = appendConfidential(values, path+"."+key, item, plaintext)
		}
	case []any:
		for i, item := range t {
			values, _ = appendConfidential(values, path+"."+strconv.Itoa(i), item, plaintext)
		}
	}
	switch v.(type) {
	case nil, string:
	default: // numbers and booleans; objects and arrays without plaintext in them
		if b, err := json.Marshal(v); err == nil && whole {
			add(string(b))
		}
	}
	return values, whole
}
