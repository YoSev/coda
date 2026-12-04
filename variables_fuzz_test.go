package coda

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

const fuzzDocument = `{"store": {"s": "Hello: World | x", "n": 1000000, "arr": ["a", "b", 3], "obj": {"k": [1, {"z": null}]}, "raw": "{\"a\":[1]}"}, "secrets": {"t": "token"}}`

// FuzzResolveString checks that no input string makes variable resolution panic.
func FuzzResolveString(f *testing.F) {
	for _, seed := range []string{
		"plain",
		"${store.s}",
		"x=${store.obj} y=${store.arr | join:-}",
		"${store.s | replace:\\::- | upper | substring:2:5}",
		"${store.s | split:\\| | join:\\}}",
		"${store.raw | jsonDecode | jsonEncode | base64Encode | base64Decode}",
		"${store.n | string | sha256 | md5 | sha1 | sha512}",
		"${store.arr | substring:-3:99 | replace:a:b}",
		"${store.s | substring:9:2}",
		"${store.s | join:\\ }",
		"${ store.s |}",
		"${store.s | replace:\\",
		"${}${${store.s}}",
		"${store.s | base64DecodeAsByteArray | trim | lower}",
	} {
		f.Add(seed)
	}
	doc := []byte(fuzzDocument)
	f.Fuzz(func(t *testing.T, input string) {
		out := resolveString(input, doc)
		if _, err := json.Marshal(out); err != nil {
			t.Fatalf("result of %q cannot be marshalled: %v", input, err)
		}
	})
}

// escapeFilterArg escapes every character with a meaning inside a filter.
func escapeFilterArg(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', ':', '|', '}', ' ', '\t', '\n', '\r':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// FuzzReplaceFilterEscapes checks that any text, escaped, survives as a
// filter argument: "replace:<old>:<new>" must behave like strings.ReplaceAll.
func FuzzReplaceFilterEscapes(f *testing.F) {
	f.Add("a:b|c}d", ":", " - ")
	f.Add("  spaced  ", " ", "\\")
	f.Add("line\nbreak", "\n", "|")
	f.Add("x", "x", "")
	f.Fuzz(func(t *testing.T, value, old, new string) {
		if old == "" || !utf8.ValidString(value) || !utf8.ValidString(old) || !utf8.ValidString(new) {
			t.Skip()
		}
		doc, _ := json.Marshal(map[string]any{"store": map[string]string{"v": value}})
		input := "${store.v | replace:" + escapeFilterArg(old) + ":" + escapeFilterArg(new) + "}"

		got := resolveString(input, doc)
		if want := strings.ReplaceAll(value, old, new); got != want {
			t.Fatalf("%s on %q = %q, want %q", input, value, got, want)
		}
	})
}

// FuzzParseFilters checks that parsing and applying arbitrary filters never panics.
func FuzzParseFilters(f *testing.F) {
	for _, seed := range []string{"| upper", "|join:\\|", "| substring:1:", "| replace:a\\:b:c | split", "|||", "| :x", "\\"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		for _, filter := range parseFilters(raw) {
			for _, val := range []any{"text", []any{"a", 1.0}, map[string]any{"k": "v"}, 1.5, nil} {
				applySingleFilter(val, filter)
			}
		}
	})
}
