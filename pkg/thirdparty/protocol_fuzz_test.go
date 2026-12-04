package thirdparty

import (
	"encoding/json"
	"testing"
)

// FuzzParseResponse checks that no program output makes parsing panic, and
// that a successful parse always yields valid JSON.
func FuzzParseResponse(f *testing.F) {
	for _, seed := range []string{
		`{"result": {"a": 1}}`,
		`{"error": "boom"}`,
		`{"error": null, "result": 1}`,
		`{"error": {"code": 1}}`,
		`{}`,
		`[]`,
		`null`,
		`not json`,
		"",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, out []byte) {
		result, err := parseResponse(out, "fuzz")
		if err == nil && !json.Valid(result) {
			t.Fatalf("parseResponse(%q) returned invalid JSON %q", out, result)
		}
	})
}
