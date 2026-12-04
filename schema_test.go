package coda

import (
	"os"
	"strings"
	"testing"
)

func validate(operations string) error {
	return New().validateSchema(`{"operations": ` + operations + `}`)
}

func TestSchemaAcceptsValidOperations(t *testing.T) {
	cases := map[string]string{
		"plain":                      `{"a": {"entrypoint": true, "action": "string.upper", "params": {"value": "x"}, "store": "x", "onSuccess": "b"}}`,
		"variable for typed param":   `{"a": {"action": "time.sleep", "params": {"value": "${store.delay}"}}}`,
		"integer param":              `{"a": {"action": "time.sleep", "params": {"value": 10}}}`,
		"any-typed param":            `{"a": {"action": "utils.compare", "params": {"left": 5, "operator": "gt", "right": {"x": 1}}}}`,
		"no params at all":           `{"a": {"action": "os.name"}}`,
		"empty params without defs":  `{"a": {"action": "os.name", "params": {}}}`,
		"optional param omitted":     `{"a": {"action": "utils.compare", "params": {"left": "", "operator": "empty"}}}`,
		"third-party with all flags": `{"a": {"action": "thirdparty.call", "params": {"command": "bash", "fn": "x", "args": {}, "sendStore": true, "sendSecrets": false, "timeout": 100}}}`,
	}
	for name, ops := range cases {
		if err := validate(ops); err != nil {
			t.Errorf("%s: expected valid, got %v", name, err)
		}
	}
}

func TestSchemaRejectsInvalidOperations(t *testing.T) {
	cases := map[string]struct {
		ops     string
		errPart string
	}{
		"unknown action":         {`{"a": {"action": "does.not.exist"}}`, "action"},
		"missing action":         {`{"a": {"params": {}}}`, "action"},
		"unknown param":          {`{"a": {"action": "string.upper", "params": {"value": "x", "bogus": 1}}}`, "bogus"},
		"missing mandatory":      {`{"a": {"action": "string.upper", "params": {}}}`, "value"},
		"missing params":         {`{"a": {"action": "string.upper"}}`, "params"},
		"wrong param type":       {`{"a": {"action": "time.sleep", "params": {"value": true}}}`, "params.value"},
		"value not in enum":      {`{"a": {"action": "utils.compare", "params": {"left": 1, "operator": "between"}}}`, "params.operator"},
		"unknown operation prop": {`{"a": {"action": "os.name", "onSucess": "b"}}`, "onSucess"},
		"wrong operation prop":   {`{"a": {"action": "os.name", "async": "yes"}}`, "async"},
	}
	for name, tc := range cases {
		err := validate(tc.ops)
		if err == nil {
			t.Errorf("%s: expected an error", name)
			continue
		}
		if !strings.Contains(err.Error(), tc.errPart) {
			t.Errorf("%s: expected error mentioning %q, got %v", name, tc.errPart, err)
		}
	}
}

func TestSchemaAcceptsExampleWorkflows(t *testing.T) {
	for _, path := range []string{"_test/assets/coda.test.json", "_test/thirdparty/workflow.json"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := New().validateSchema(string(b)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestSchemaIsDeterministic(t *testing.T) {
	first := New().Schema()
	jsonSchema.populateSchema(VERSION)
	resetSchema() // force regeneration
	if second := New().Schema(); first != second {
		t.Error("schema output differs between generations")
	}
}
