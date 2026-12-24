package fn

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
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
		return nil, errors.New(Redact(err.Error(), env.Secrets))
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
	values := make([]string, 0, len(secrets))
	for _, raw := range secrets {
		values = appendSecretValues(values, raw)
	}
	// longest first, so a secret containing another one is replaced as a whole
	sort.Slice(values, func(i, k int) bool { return len(values[i]) > len(values[k]) })
	for _, v := range values {
		s = strings.ReplaceAll(s, v, "***")
	}
	return s
}

// appendSecretValues appends the texts of a secret value to redact, see Redact.
func appendSecretValues(values []string, raw json.RawMessage) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		if text := strings.TrimSpace(string(raw)); len(text) >= minRedactLen {
			values = append(values, text)
		}
		return values
	}
	return appendRedactable(values, v)
}

func appendRedactable(values []string, v any) []string {
	add := func(text string) {
		if len(text) >= minRedactLen {
			values = append(values, text)
		}
	}
	switch t := v.(type) {
	case nil:
	case string:
		add(t)
	case map[string]any:
		if b, err := json.Marshal(t); err == nil {
			add(string(b))
		}
		for _, item := range t {
			values = appendRedactable(values, item)
		}
	case []any:
		if b, err := json.Marshal(t); err == nil {
			add(string(b))
		}
		for _, item := range t {
			values = appendRedactable(values, item)
		}
	default: // numbers and booleans
		if b, err := json.Marshal(t); err == nil {
			add(string(b))
		}
	}
	return values
}
