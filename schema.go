package coda

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/xeipuuv/gojsonschema"
	"github.com/yosev/coda/pkg/fn"
)

//go:embed coda.schema.json
var jsonSchemaRaw string
var jsonSchema = &Schema{}

type Schema struct {
	Schema               string                    `json:"$schema"`
	Title                string                    `json:"title,omitempty"`
	Version              string                    `json:"version,omitempty"`
	Type                 string                    `json:"type"`
	Properties           SchemaProperties          `json:"properties"`
	Required             []string                  `json:"required,omitempty"`
	AdditionalProperties bool                      `json:"additionalProperties"`
	Defs                 map[string]map[string]any `json:"$defs,omitempty"`
}

type SchemaProperties struct {
	Coda       *SchemaCodaProperty       `json:"coda,omitempty"`
	Secrets    *SchemaSecretsProperty    `json:"secrets,omitempty"`
	Store      *SchemaStoreProperty      `json:"store,omitempty"`
	Operations *SchemaOperationsProperty `json:"operations,omitempty"`
}

type SchemaCodaProperty struct {
	Type                 string                        `json:"type"`
	Properties           map[string]SchemaCodaProperty `json:"properties,omitempty"`
	Required             []string                      `json:"required,omitempty"`
	AdditionalProperties bool                          `json:"additionalProperties"`
}

type SchemaStoreProperty struct {
	Type                 string   `json:"type"`
	Required             []string `json:"required,omitempty"`
	AdditionalProperties bool     `json:"additionalProperties"`
}
type SchemaSecretsProperty struct {
	Type                 string   `json:"type"`
	Required             []string `json:"required,omitempty"`
	AdditionalProperties bool     `json:"additionalProperties"`
}

// SchemaOperationsProperty describes the "operations" object: every value
// (one per operation uid) must match AdditionalProperties.
type SchemaOperationsProperty struct {
	Type                 string     `json:"type"`
	AdditionalProperties *SchemaRef `json:"additionalProperties"`
}

type SchemaRef struct {
	Ref string `json:"$ref"`
}

func init() {
	new().Schema()
}

var schema = ""

// Get the JSON schema for the Coda engine.
func (c *Coda) Schema() string {
	if schema == "" {
		err := json.Unmarshal([]byte(jsonSchemaRaw), jsonSchema)
		if err != nil {
			panic("Failed to parse JSON schema: " + err.Error())
		}
		jsonSchema.populateSchema(VERSION)

		b, _ := json.Marshal(jsonSchema)
		schema = string(b)
	}
	return schema
}

// validateSchema validates the input against the JSON schema
func (c *Coda) validateSchema(input string) error {
	// TODO allow string wildcards for type integer (type: ["integer","string"])
	schema := gojsonschema.NewStringLoader(c.Schema())
	jsonLoader := gojsonschema.NewStringLoader(input)
	result, err := gojsonschema.Validate(schema, jsonLoader)

	if err != nil {
		return err
	}
	if !result.Valid() {
		return fmt.Errorf("invalid JSON: %s", strings.Join(schemaErrorMessages(result.Errors()), "; "))
	}
	return nil
}

// schemaErrorMessages drops the generic errors the per-action if/then rules
// add on top of the actual problem ("Must validate "then" as "if" was valid",
// "Must validate all the schemas (allOf)").
func schemaErrorMessages(errs []gojsonschema.ResultError) []string {
	messages := []string{}
	for _, e := range errs {
		if e.Type() == "condition_then" || e.Type() == "number_all_of" {
			continue
		}
		messages = append(messages, e.String())
	}
	if len(messages) == 0 { // only generic errors: show them rather than nothing
		for _, e := range errs {
			messages = append(messages, e.String())
		}
	}
	return messages
}

// populateSchema fills the Schema struct with operation definitions and properties.
//
// Every value of "operations" must match $defs/Operation. That definition
// restricts "action" to the known actions and, through one if/then rule per
// action, validates the rest of the operation against $defs/Operation_<action>.
// Compared to a plain anyOf over all actions, this reports the error of the
// matching action (e.g. "params.left: Invalid type") instead of "must match
// one of anyOf".
func (s *Schema) populateSchema(version string) {
	s.Version = version
	s.Defs = map[string]map[string]any{}

	actions := slices.Sorted(maps.Keys(fns.GetFns())) // deterministic output
	rules := make([]any, 0, len(actions))

	for _, action := range actions {
		defName := "Operation_" + action
		s.Defs[defName] = operationSchema(action, fns.GetFns()[action])

		rules = append(rules, map[string]any{
			"if": map[string]any{
				"properties": map[string]any{"action": map[string]any{"const": action}},
				"required":   []string{"action"},
			},
			"then": map[string]any{"$ref": "#/$defs/" + defName},
		})
	}

	s.Defs["Operation"] = map[string]any{
		"type":     "object",
		"required": []string{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": actions},
		},
		"allOf": rules,
	}

	s.Properties.Operations = &SchemaOperationsProperty{
		Type:                 "object",
		AdditionalProperties: &SchemaRef{Ref: "#/$defs/Operation"},
	}
}

// operationSchema builds the schema of a single operation using the given action.
func operationSchema(action string, entry *fn.FnEntry) map[string]any {
	properties := map[string]any{
		"action":     map[string]any{"type": "string", "const": action},
		"entrypoint": map[string]string{"type": "boolean"},
		"store":      map[string]string{"type": "string"},
		"onSuccess":  map[string]string{"type": "string"},
		"onFail":     map[string]string{"type": "string"},
		"async":      map[string]string{"type": "boolean"},
	}
	required := []string{"action"}

	paramProps := map[string]any{}
	requiredParams := []string{}
	for _, parameter := range entry.Parameters {
		paramProps[parameter.Name] = parameterSchema(parameter)
		if parameter.Mandatory {
			requiredParams = append(requiredParams, parameter.Name)
		}
	}
	if len(requiredParams) > 0 {
		required = append(required, "params")
	}
	// operations without parameters may still send an empty params object
	properties["params"] = map[string]any{
		"type":                 "object",
		"properties":           paramProps,
		"required":             requiredParams,
		"additionalProperties": false,
	}

	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             required,
		"additionalProperties": false,
	}
}

// parameterSchema converts a parameter definition. An empty type means
// "string", "any" allows every type, and "a,b" allows several types. Strings
// are always allowed, so ${...} variables can be used for every parameter.
func parameterSchema(parameter fn.FnParameter) map[string]any {
	prop := map[string]any{}

	switch {
	case parameter.Type == "any":
		// no type restriction
	case parameter.Type == "":
		prop["type"] = []string{"string"}
	default:
		types := strings.Split(parameter.Type, ",")
		if !slices.Contains(types, "string") {
			types = append(types, "string")
		}
		prop["type"] = types
	}

	if len(parameter.Enum) > 0 {
		prop["enum"] = parameter.Enum
	}
	return prop
}
