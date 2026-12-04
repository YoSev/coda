package coda

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

func (c *Coda) resolveVariables(in json.RawMessage) (json.RawMessage, error) {
	if len(in) == 0 {
		return in, nil // No input to resolve
	}
	c.updateStats(func(s *CodaStats) { s.VariablesTotal++ })

	// Marshal a snapshot of `c` so we can use gjson to query it
	codaJSON, err := c.variableSource()
	if err != nil {
		return nil, fmt.Errorf("failed to marshal Coda struct: %w", err)
	}

	// Unmarshal the input into an interface{}
	var input any
	if err := json.Unmarshal(in, &input); err != nil {
		return nil, fmt.Errorf("failed to unmarshal input: %w", err)
	}

	// Recursively resolve variables in the data
	resolved := resolveValue(input, codaJSON)

	// Re-marshal to JSON
	out, err := json.Marshal(resolved)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal resolved result: %w", err)
	}

	c.updateStats(func(s *CodaStats) { s.VariablesSuccessfulTotal++ })
	return json.RawMessage(out), nil
}

// variableSource returns the document variables are evaluated against. Logs
// and stats are copied under their own locks, since async operations write
// them concurrently.
func (c *Coda) variableSource() ([]byte, error) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return json.Marshal(struct {
		Coda       *CodaSettings              `json:"coda,omitempty"`
		Logs       []LogEntry                 `json:"logs,omitempty"`
		Stats      *CodaStats                 `json:"stats,omitempty"`
		Store      map[string]json.RawMessage `json:"store"`
		Secrets    map[string]json.RawMessage `json:"secrets"`
		Operations map[string]Operation       `json:"operations,omitempty"`
	}{c.Coda, c.logs(), c.statsSnapshot(), c.Store, c.Secrets, c.Operations})
}

func resolveValue(val any, codaJSON []byte) any {
	switch v := val.(type) {
	case map[string]any:
		for key, value := range v {
			v[key] = resolveValue(value, codaJSON)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = resolveValue(item, codaJSON)
		}
		return v
	case string:
		return resolveString(v, codaJSON)
	default:
		return val
	}
}

// variablePattern matches ${path} and ${path | filter:arg | ...}. Inside
// the filters, a backslash escapes the next character, e.g. \} or \|.
var variablePattern = regexp.MustCompile(`(?s)\$\{\s*([^}|]+?)\s*(\|(?:\\.|[^}\\])*)?\}`)

func resolveString(input string, codaJSON []byte) any {
	matches := variablePattern.FindAllStringSubmatch(input, -1)

	if len(matches) == 1 && strings.TrimSpace(input) == matches[0][0] {
		path := matches[0][1] // variable path trimmed
		filters := parseFilters(matches[0][2])
		val := gjson.GetBytes(codaJSON, path)
		return applyFilterChain(val, filters)
	}

	result := input
	for _, match := range matches {
		full := match[0]
		path := match[1]
		filters := parseFilters(match[2])

		val := gjson.GetBytes(codaJSON, path)
		result = strings.ReplaceAll(result, full, toText(applyFilterChain(val, filters)))
	}

	return result
}

// toText converts a value for insertion into a longer string: strings as
// they are, missing and null values as "", objects and arrays as JSON.
func toText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// parseFilters parses "| name:arg | name:arg:arg". A backslash escapes the
// next character, so arguments can contain ":", "|", "}" and spaces at
// their edges: "replace:\::-" replaces ":" with "-".
func parseFilters(raw string) []Filter {
	var filters []Filter
	raw = trimUnescaped(raw)
	raw = strings.TrimPrefix(raw, "|")
	if raw == "" {
		return filters
	}
	for _, part := range splitUnescaped(raw, '|', -1) {
		part = trimUnescaped(part)
		if part == "" {
			continue
		}
		// Split filter name and optional argument (e.g., "join" or "join:/")
		sub := splitUnescaped(part, ':', 2)
		f := Filter{Name: strings.TrimSpace(sub[0])}
		if len(sub) == 2 {
			f.Arg = trimUnescaped(sub[1])
		}
		filters = append(filters, f)
	}
	return filters
}

// Filter is one filter of a variable. Arg is the raw argument text, with
// escapes still in place.
type Filter struct {
	Name string
	Arg  string
}

// arg returns the whole argument with escapes resolved.
func (f Filter) arg() string {
	return unescape(f.Arg)
}

// args splits the argument on unescaped ":" into at most n parts (n < 0: no
// limit) and resolves the escapes of each part.
func (f Filter) args(n int) []string {
	if f.Arg == "" {
		return nil
	}
	parts := splitUnescaped(f.Arg, ':', n)
	for i, p := range parts {
		parts[i] = unescape(p)
	}
	return parts
}

// splitUnescaped splits s on sep characters that are not escaped with a
// backslash, into at most n parts (n < 0: no limit). Escapes are kept.
func splitUnescaped(s string, sep byte, n int) []string {
	var parts []string
	last := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++ // skip the escaped character
		case s[i] == sep && (n < 0 || len(parts) < n-1):
			parts = append(parts, s[last:i])
			last = i + 1
		}
	}
	return append(parts, s[last:])
}

// trimUnescaped trims whitespace, except a trailing space escaped with a backslash.
func trimUnescaped(s string) string {
	s = strings.TrimLeft(s, " \t\n\r")
	for len(s) > 0 && strings.ContainsRune(" \t\n\r", rune(s[len(s)-1])) {
		backslashes := 0
		for i := len(s) - 2; i >= 0 && s[i] == '\\'; i-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break // escaped
		}
		s = s[:len(s)-1]
	}
	return s
}

// unescape replaces every backslash escape with the escaped character.
func unescape(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func applyFilterChain(val gjson.Result, filters []Filter) any {
	current := parseRaw(val)

	for _, filter := range filters {
		current = applySingleFilter(current, filter)
	}
	return current
}

func applySingleFilter(val any, filter Filter) any {
	switch filter.Name {
	case "string":
		return fmt.Sprintf("%v", val)
	case "substring":
		parts := filter.args(-1)
		// Expect 1 or 2 numeric args
		if len(parts) == 0 || len(parts) > 2 {
			return val
		}

		// Parse start index
		start, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			return val
		}

		// Parse end index if provided
		end := -1
		if len(parts) == 2 && parts[1] != "" {
			if e, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil {
				end = e
			}
		}

		// Handle string input
		if s, ok := val.(string); ok {
			// fix out-of-range
			if start < 0 {
				start = 0
			}
			if start > len(s) {
				return ""
			}
			if end == -1 || end > len(s) {
				end = len(s)
			}
			if end < start {
				end = start
			}

			return s[start:end]
		}

		// Handle []any input
		if arr, ok := val.([]any); ok {
			if start < 0 {
				start = 0
			}
			if start > len(arr) {
				return []any{}
			}
			if end == -1 || end > len(arr) {
				end = len(arr)
			}
			if end < start {
				end = start
			}

			return arr[start:end]
		}

		return val
	case "join":
		del := ","
		if filter.Arg != "" {
			del = filter.arg()
		}
		// Use reflection to support slices of any type
		rVal := reflect.ValueOf(val)
		if rVal.Kind() != reflect.Slice {
			return val
		}
		parts := make([]string, rVal.Len())
		for i := 0; i < rVal.Len(); i++ {
			parts[i] = fmt.Sprintf("%v", rVal.Index(i).Interface())
		}
		return strings.Join(parts, del)
	case "replace":
		parts := filter.args(2)
		if len(parts) != 2 {
			return val
		}
		old := parts[0]
		new := parts[1]
		if s, ok := val.(string); ok {
			return strings.ReplaceAll(s, old, new)
		}
		if arr, ok := val.([]any); ok {
			for i, item := range arr {
				if strItem, ok := item.(string); ok {
					arr[i] = strings.ReplaceAll(strItem, old, new)
				}
			}
			return arr
		}
		return val
	case "upper":
		if s, ok := val.(string); ok {
			return strings.ToUpper(s)
		}
	case "lower":
		if s, ok := val.(string); ok {
			return strings.ToLower(s)
		}
	case "trim":
		if s, ok := val.(string); ok {
			return strings.TrimSpace(s)
		}
	case "split":
		if s, ok := val.(string); ok {
			del := "."
			if filter.Arg != "" {
				del = filter.arg()
			}
			return strings.Split(s, del)
		}
	case "md5":
		if s, ok := val.(string); ok {
			hash := md5.Sum([]byte(s))
			return fmt.Sprintf("%x", hash)
		}
	case "sha1":
		if s, ok := val.(string); ok {
			hash := sha1.New()
			hash.Write([]byte(s))
			hashBytes := hash.Sum(nil)
			return fmt.Sprintf("%x", hashBytes)
		}
	case "sha256":
		if s, ok := val.(string); ok {
			hash := sha256.New()
			hash.Write([]byte(s))
			hashBytes := hash.Sum(nil)
			return fmt.Sprintf("%x", hashBytes)
		}
	case "sha512":
		if s, ok := val.(string); ok {
			hash := sha512.New()
			hash.Write([]byte(s))
			hashBytes := hash.Sum(nil)
			return fmt.Sprintf("%x", hashBytes)
		}
	case "jsonDecode":
		if s, ok := val.(string); ok {
			var b any
			err := json.Unmarshal([]byte(s), &b)
			if err != nil {
				return s
			}
			return b
		}
	case "jsonEncode":
		b, err := json.Marshal(val)
		if err != nil {
			return val
		}
		return string(b)
	case "base64Decode":
		if s, ok := val.(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return s
			}
			return string(b)
		}
	case "base64DecodeAsByteArray":
		if s, ok := val.(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return s
			}
			return b
		}
	case "base64Encode":
		if s, ok := val.(string); ok {
			return base64.StdEncoding.EncodeToString([]byte(s))
		}
	}
	return val
}

func parseRaw(v gjson.Result) any {
	if v.Type == gjson.String {
		return v.String()
	}
	var out any
	err := json.Unmarshal([]byte(v.Raw), &out)
	if err != nil {
		return v.String()
	}
	return out
}
