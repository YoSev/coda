package coda

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yosev/coda/pkg/fn"
)

// recordingStore is a MemorySecretStore that records the options of every Set.
type recordingStore struct {
	*fn.MemorySecretStore
	opts map[string]fn.SecretOptions
}

func (s *recordingStore) Set(ctx context.Context, key string, value json.RawMessage, opts fn.SecretOptions) error {
	s.opts[key] = opts
	return s.MemorySecretStore.Set(ctx, key, value, opts)
}

// TestSecretFunctions keeps values of any kind beyond a run: one run stores them, the next
// (of another workflow, with the same store) loads them into its secrets; they are never
// part of the output and masked in the logs, also inside objects and arrays.
func TestSecretFunctions(t *testing.T) {
	store := &recordingStore{MemorySecretStore: fn.NewMemorySecretStore(), opts: map[string]fn.SecretOptions{}}

	login := mustLoad(t, `{"coda": {"logs": true}, "secrets": {"password": "hunter22"}, "operations": {
		"cookie": {"entrypoint": true, "action": "string", "params": {"value": "session=${secrets.password}-abc"}, "secret": "login.cookie", "onSuccess": "save"},
		"save": {"action": "secret.set", "params": {"key": "session", "value": {"cookie": "${secrets.login.cookie}", "hosts": ["a.example", "b.example"], "n": 4711}, "ttl": 3600}, "onSuccess": "flag"},
		"flag": {"action": "secret.set", "params": {"key": "flag", "value": true, "plaintext": true}}
	}}`)
	login.SetSecretStore(store)
	if err := login.Run(); err != nil {
		t.Fatal(err)
	}
	out, _ := login.Marshal()
	if strings.Contains(string(out), "session=") || strings.Contains(string(out), "hunter22") {
		t.Errorf("the output has secrets: %s", out)
	}
	if want := (fn.SecretOptions{TTL: time.Hour}); store.opts["session"] != want {
		t.Errorf("session options %+v", store.opts["session"])
	}
	if want := (fn.SecretOptions{Plaintext: true}); store.opts["flag"] != want {
		t.Errorf("flag options %+v", store.opts["flag"])
	}

	use := mustLoad(t, `{"coda": {"logs": true}, "operations": {
		"load": {"entrypoint": true, "action": "secret.get", "params": {"key": "session"}, "secret": "session", "onSuccess": "flag"},
		"flag": {"action": "secret.get", "params": {"key": "flag"}, "store": "flag", "onSuccess": "missing"},
		"missing": {"action": "secret.get", "params": {"key": "nope", "default": {"fallback": [1, 2]}}, "store": "fallback", "onSuccess": "leak"},
		"leak": {"action": "string", "params": {"value": "cookie ${secrets.session.cookie} on ${secrets.session.hosts}"}, "secret": "copy", "onSuccess": "fail"},
		"fail": {"action": "secret.get", "params": {"key": "${secrets.session.cookie}"}}
	}}`)
	use.SetSecretStore(store)
	err := use.Run()
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("a missing secret without default should fail: %v", err)
	}
	use.mutex.RLock()
	session := string(use.Secrets["session"])
	use.mutex.RUnlock()
	if session != `{"cookie":"session=hunter22-abc","hosts":["a.example","b.example"],"n":4711}` {
		t.Errorf("loaded secret %s", session)
	}
	if got := storeValue(t, use, "flag"); got != "true" {
		t.Errorf("flag %s", got)
	}
	if got := storeValue(t, use, "fallback"); got != `{"fallback":[1,2]}` {
		t.Errorf("default %s", got)
	}
	out, _ = use.Marshal()
	if strings.Contains(string(out), `"session"`) || strings.Contains(string(out), "hunter22-abc\"") {
		t.Errorf("the output has the loaded secret: %s", out)
	}
	for _, l := range use.logs() {
		if text := l.Message + l.Error; strings.Contains(text, "hunter22") || strings.Contains(text, "a.example") {
			t.Errorf("unmasked log entry: %+v", l)
		}
	}
	if names := logNames(use); !strings.Contains(names, "get secret: session") || strings.Contains(names, "hunter22") {
		t.Errorf("log names %s", names)
	}

	// Delete reports whether the key existed.
	del := mustLoad(t, `{"operations": {
		"a": {"entrypoint": true, "action": "secret.delete", "params": {"key": "session"}, "store": "first", "onSuccess": "b"},
		"b": {"action": "secret.delete", "params": {"key": "session"}, "store": "second"}
	}}`)
	del.SetSecretStore(store)
	if err := del.Run(); err != nil {
		t.Fatal(err)
	}
	if storeValue(t, del, "first") != "true" || storeValue(t, del, "second") != "false" {
		t.Errorf("delete: %s, %s", storeValue(t, del, "first"), storeValue(t, del, "second"))
	}
	if _, _, err := store.Get(context.Background(), "session"); !errors.Is(err, fn.ErrSecretNotFound) {
		t.Errorf("deleted secret: %v", err)
	}
}

func logNames(c *Coda) string {
	var names []string
	for _, l := range c.logs() {
		names = append(names, l.Name)
	}
	return strings.Join(names, ",")
}

// TestSecretFunctionErrors: without a store the functions fail; null values, negative ttls
// and bad keys are rejected.
func TestSecretFunctionErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		op    string
		store bool
		want  string
	}{
		"no store":      {`{"action": "secret.get", "params": {"key": "k"}}`, false, "no secret store"},
		"null value":    {`{"action": "secret.set", "params": {"key": "k", "value": null}}`, true, "is null"},
		"negative ttl":  {`{"action": "secret.set", "params": {"key": "k", "value": 1, "ttl": -1}}`, true, "ttl"},
		"empty key":     {`{"action": "secret.delete", "params": {"key": ""}}`, true, "key"},
		"padded key":    {`{"action": "secret.delete", "params": {"key": " k"}}`, true, "key"},
		"too long key":  {`{"action": "secret.get", "params": {"key": "` + strings.Repeat("k", fn.MaxSecretKeyLength+1) + `"}}`, true, "key"},
		"missing value": {`{"action": "secret.set", "params": {"key": "k"}}`, true, "value"},
	} {
		t.Run(name, func(t *testing.T) {
			var op map[string]any
			if err := json.Unmarshal([]byte(tc.op), &op); err != nil {
				t.Fatal(err)
			}
			op["entrypoint"] = true
			doc, _ := json.Marshal(map[string]any{"operations": map[string]any{"a": op}})
			c, err := New().FromJson(string(doc))
			if err == nil {
				if tc.store {
					c.SetSecretStore(fn.NewMemorySecretStore())
				}
				err = c.Run()
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// TestSecretField: the operation's "secret" field writes into the secrets, nested with
// dots, besides "store" if both are given; the schema accepts it.
func TestSecretField(t *testing.T) {
	c := mustLoad(t, `{"secrets": {"keep": "x"}, "operations": {
		"a": {"entrypoint": true, "action": "string.upper", "params": {"value": "token"}, "secret": "auth.token", "store": "visible", "onSuccess": "b"},
		"b": {"action": "string.upper", "params": {"value": "${secrets.auth.token}-2"}, "secret": "second"}
	}}`)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if string(c.Secrets["auth"]) != `{"token":"TOKEN"}` || string(c.Secrets["second"]) != `"TOKEN-2"` || string(c.Secrets["keep"]) != `"x"` {
		t.Errorf("secrets %v", c.Secrets)
	}
	if storeValue(t, c, "visible") != `"TOKEN"` {
		t.Errorf("store %v", c.Store)
	}
	if _, err := New().FromJson(`{"operations": {"a": {"entrypoint": true, "action": "string.upper", "params": {"value": "x"}, "secret": 1}}}`); err == nil {
		t.Error("a non-string secret field should be rejected")
	}
}

// TestSecretConfidentiality: only confidential secrets are masked in the logs: those of
// coda.plaintextSecrets are not, nor plaintext ones loaded by secret.get; writing a
// confidential value over a plaintext one makes it confidential again. Locked secrets
// cannot be set.
func TestSecretConfidentiality(t *testing.T) {
	store := fn.NewMemorySecretStore()
	ctx := context.Background()
	_ = store.Set(ctx, "region", json.RawMessage(`"us-east-1x"`), fn.SecretOptions{Plaintext: true})
	_ = store.Set(ctx, "token", json.RawMessage(`"t0k3n-abc"`), fn.SecretOptions{})
	_ = store.Set(ctx, "fixed", json.RawMessage(`"fixed-value"`), fn.SecretOptions{Locked: true})

	c := mustLoad(t, `{"coda": {"logs": true, "plaintextSecrets": ["coda.region"]}, "secrets": {"coda": {"region": "eu-west-1", "apiToken": "s3cr3t-api"}}, "operations": {
		"a": {"entrypoint": true, "action": "secret.get", "params": {"key": "region"}, "secret": "loaded.region", "onSuccess": "b"},
		"b": {"action": "secret.get", "params": {"key": "token"}, "secret": "loaded.token", "onSuccess": "c"},
		"c": {"action": "secret.get", "params": {"key": "${secrets.coda.region} ${secrets.coda.apiToken} ${secrets.loaded.region} ${secrets.loaded.token}"}, "onFail": "d"},
		"d": {"action": "string", "params": {"value": "x"}, "secret": "loaded.region", "onSuccess": "e"},
		"e": {"action": "secret.get", "params": {"key": "again ${secrets.loaded.region}"}, "onFail": "f"},
		"f": {"action": "secret.set", "params": {"key": "fixed", "value": 1}}
	}}`)
	c.SetSecretStore(store)
	err := c.Run()
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("setting a locked secret should fail: %v", err)
	}
	var failed []string
	for _, l := range c.logs() {
		if l.Error != "" {
			failed = append(failed, l.Error)
		}
	}
	if len(failed) != 3 {
		t.Fatalf("errors %q", failed)
	}
	if want := `secret "eu-west-1 *** us-east-1x ***" not found`; failed[0] != want {
		t.Errorf("got  %s\nwant %s", failed[0], want)
	}
	// loaded.region holds "x" now, confidential but too short to mask: what matters is that
	// it is no longer listed as plaintext.
	if slices.Contains(c.Coda.PlaintextSecrets, "loaded.region") || !slices.Contains(c.Coda.PlaintextSecrets, "coda.region") {
		t.Errorf("plaintext %v", c.Coda.PlaintextSecrets)
	}
}
