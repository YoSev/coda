package coda

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func thirdPartyWorkflow(t *testing.T, operations string) *Coda {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := filepath.Abs("_test/thirdparty/catalog.sh")
	if err != nil {
		t.Fatal(err)
	}
	scriptJSON, _ := json.Marshal(script)

	workflow := `{
		"store": {"user": {"name": "Alice"}},
		"secrets": {"apiToken": "super-secret-token"},
		"operations": ` + strings.ReplaceAll(operations, "$SCRIPT", string(scriptJSON)) + `
	}`

	c, err := New().FromJson(workflow)
	if err != nil {
		t.Fatalf("invalid workflow: %v", err)
	}
	return c
}

func TestThirdPartyCallStoresResult(t *testing.T) {
	c := thirdPartyWorkflow(t, `{
		"greet": {
			"entrypoint": true,
			"action": "thirdparty.call",
			"params": {"command": "bash", "arguments": [$SCRIPT], "fn": "greet", "args": {"name": "${store.user.name}"}},
			"store": "greeting",
			"onSuccess": "keys"
		},
		"keys": {
			"action": "thirdparty.call",
			"params": {"command": "bash", "arguments": [$SCRIPT], "fn": "storeKeys", "sendStore": true},
			"store": "keys",
			"onSuccess": "secret"
		},
		"secret": {
			"action": "thirdparty.call",
			"params": {"command": "bash", "arguments": [$SCRIPT], "fn": "hasSecret", "args": {"key": "apiToken"}, "sendSecrets": true},
			"store": "hasSecret",
			"onSuccess": "noSecret"
		},
		"noSecret": {
			"action": "thirdparty.call",
			"params": {"command": "bash", "arguments": [$SCRIPT], "fn": "hasSecret", "args": {"key": "apiToken"}},
			"store": "hasSecretWithoutSending"
		}
	}`)

	if err := c.Run(); err != nil {
		t.Fatal(err)
	}

	expect := map[string]string{
		"greeting":                `{"greeting":"Hello, Alice!"}`,
		"keys":                    `["greeting","user"]`, // snapshot taken after "greet" stored its result
		"hasSecret":               `true`,
		"hasSecretWithoutSending": `false`,
	}
	for key, want := range expect {
		if got := string(c.Store[key]); got != want {
			t.Errorf("store[%q] = %s, want %s", key, got, want)
		}
	}
}

func TestThirdPartyCallRedactsSecretsInErrors(t *testing.T) {
	c := thirdPartyWorkflow(t, `{
		"leak": {
			"entrypoint": true,
			"action": "thirdparty.call",
			"params": {"command": "bash", "arguments": [$SCRIPT], "fn": "leakSecret", "args": {"key": "apiToken"}, "sendSecrets": true}
		}
	}`)

	err := c.Run()
	if err == nil {
		t.Fatal("expected the run to fail")
	}
	if strings.Contains(err.Error(), "super-secret-token") || !strings.Contains(err.Error(), "the secret is ***") {
		t.Errorf("secret not redacted: %v", err)
	}
}

func TestThirdPartyCallFailureFollowsOnFail(t *testing.T) {
	c := thirdPartyWorkflow(t, `{
		"crash": {
			"entrypoint": true,
			"action": "thirdparty.call",
			"params": {"command": "bash", "arguments": [$SCRIPT], "fn": "crash"},
			"store": "never",
			"onFail": "fallback"
		},
		"fallback": {
			"action": "string.upper",
			"params": {"value": "recovered"},
			"store": "fallback"
		}
	}`)

	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Store["never"]; ok {
		t.Error("failed call must not store a result")
	}
	if got := string(c.Store["fallback"]); got != `"RECOVERED"` {
		t.Errorf("onFail branch not executed, store[fallback] = %s", got)
	}
}
