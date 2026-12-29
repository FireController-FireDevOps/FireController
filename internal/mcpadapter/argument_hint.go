package mcpadapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// genericArgumentsMessage is the shared invalid_arguments text that names no field.
var genericArgumentsMessage = invalidArguments().Message

var schemaFieldName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// fieldDiagnostic names one rejected argument and what it must be.
func fieldDiagnostic(field, want string) *Diagnostic {
	return &Diagnostic{Code: "invalid_arguments", Message: field + " must be " + want + ".", Action: "Correct " + field + " and call again. No request was sent.", Details: map[string]any{"field": field}}
}

// explainInvalidArguments turns the generic invalid_arguments diagnostic into
// one that names the failing field, by checking the arguments against the
// tool's declared input schema. Messages are built from the schema, never from
// the submitted values. Other errors, and arguments the schema accepts
// (rejected for a reason the schema cannot express), are returned unchanged.
func explainInvalidArguments(err error, schema map[string]any, raw json.RawMessage) error {
	var d *Diagnostic
	if len(raw) > 256<<10 || !errors.As(err, &d) || d.Code != "invalid_arguments" || d.Message != genericArgumentsMessage || d.Details != nil || schema == nil {
		return err
	}
	// The handler has already removed the connector selectors from raw.
	schema = maps.Clone(schema)
	if properties, ok := schema["properties"].(map[string]any); ok {
		properties = maps.Clone(properties)
		delete(properties, "project")
		delete(properties, "as_worker")
		schema["properties"] = properties
	}
	if required, ok := schema["required"].([]string); ok {
		schema["required"] = slices.DeleteFunc(slices.Clone(required), func(name string) bool { return name == "project" || name == "as_worker" })
	}
	data, marshalErr := json.Marshal(schema)
	if marshalErr != nil {
		return err
	}
	var parsed jsonschema.Schema
	if json.Unmarshal(data, &parsed) != nil {
		return err
	}
	resolved, resolveErr := parsed.Resolve(nil)
	if resolveErr != nil {
		return err
	}
	var instance any = map[string]any{}
	if len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &instance) != nil {
		return err
	}
	problem := resolved.Validate(instance)
	if problem == nil {
		return err
	}
	// The complete schema validation above remains the only validity decision.
	// Build a small explanation plan from the declared schema, not its error
	// text. Unsupported schema shapes keep the original generic diagnostic.
	var declared map[string]any
	if json.Unmarshal(data, &declared) != nil {
		return err
	}
	plan, ok := argumentSchemaPlan(declared, &parsed)
	if !ok {
		return err
	}
	problemDetail := plan.firstProblem(instance, "")
	if problemDetail == nil {
		return err
	}
	return explainArgumentProblem(err, problemDetail)
}

// argumentSchema is an explanation-only plan. It retains only declared names,
// local constraints, and child nodes. The same schema library examines local
// scalar/container constraints; this plan never accepts or rejects a request.
type argumentSchema struct {
	declared         map[string]any
	local            *jsonschema.Resolved
	properties       map[string]*argumentSchema
	names, required  []string
	items            *argumentSchema
	rejectUndeclared bool
}

type argumentProblem struct {
	path, kind string
	node       *argumentSchema
	missing    []string
}

func argumentSchemaPlan(declared map[string]any, parsed *jsonschema.Schema) (*argumentSchema, bool) {
	if parsed == nil || len(parsed.Types) != 0 {
		return nil, false
	}
	for key := range declared {
		switch key {
		case "minProperties", "if", "then", "else":
			// The full schema already checked these object rules. Explain
			// independent field errors only. If just an object rule failed,
			// firstProblem finds no field and the original error stands.
			if parsed.Type != "object" {
				return nil, false
			}
		case "type", "required", "additionalProperties", "enum", "pattern", "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "properties", "items", "title", "description", "default", "examples", "$comment", "deprecated", "readOnly", "writeOnly":
		default:
			return nil, false
		}
	}
	switch parsed.Type {
	case "", "object", "array", "string", "integer", "number", "boolean", "null":
	default:
		return nil, false
	}
	// Only known scalar/container constraints are used on this node. Child
	// constraints are handled independently in sorted declared-name order.
	own := jsonschema.Schema{Type: parsed.Type, Enum: slices.Clone(parsed.Enum), Pattern: parsed.Pattern,
		Minimum: parsed.Minimum, Maximum: parsed.Maximum, MinLength: parsed.MinLength, MaxLength: parsed.MaxLength,
		MinItems: parsed.MinItems, MaxItems: parsed.MaxItems}
	local, err := own.Resolve(nil)
	if err != nil {
		return nil, false
	}
	if values, present := declared["enum"]; present {
		list, ok := values.([]any)
		if !ok || len(list) == 0 {
			return nil, false
		}
		labels := make([]string, 0, len(list))
		for _, value := range list {
			switch value := value.(type) {
			case string:
				labels = append(labels, value)
			case float64, bool:
				labels = append(labels, fmt.Sprint(value))
			case nil:
				labels = append(labels, "null")
			default:
				return nil, false
			}
		}
		// This map came from the marshalled declared schema, not the input.
		declared["enum"] = labels
	}
	node := &argumentSchema{declared: declared, local: local, properties: map[string]*argumentSchema{}, required: slices.Clone(parsed.Required)}
	if raw, present := declared["properties"]; present {
		properties, ok := raw.(map[string]any)
		if !ok || len(properties) != len(parsed.Properties) {
			return nil, false
		}
		node.names = slices.Sorted(maps.Keys(properties))
		for _, name := range node.names {
			child, ok := properties[name].(map[string]any)
			if !ok || !schemaFieldName.MatchString(name) {
				return nil, false
			}
			plan, ok := argumentSchemaPlan(child, parsed.Properties[name])
			if !ok {
				return nil, false
			}
			node.properties[name] = plan
		}
	}
	for _, name := range node.required {
		if node.properties[name] == nil {
			return nil, false
		}
	}
	if raw, present := declared["additionalProperties"]; present {
		allowed, ok := raw.(bool)
		if !ok {
			return nil, false
		}
		node.rejectUndeclared = !allowed
	}
	if raw, present := declared["items"]; present {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil, false
		}
		node.items, ok = argumentSchemaPlan(item, parsed.Items)
		if !ok {
			return nil, false
		}
	}
	return node, true
}

func argumentFieldPath(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func (node *argumentSchema) firstProblem(value any, path string) *argumentProblem {
	if node.local.Validate(value) != nil {
		return &argumentProblem{path: path, kind: "constraint", node: node}
	}
	if object, ok := value.(map[string]any); ok {
		var missing []string
		for _, name := range node.required {
			if _, present := object[name]; !present {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			// Preserve the existing top-level declaration-order message;
			// nested paths select the first declared field in sorted order.
			if path != "" {
				slices.Sort(missing)
			}
			return &argumentProblem{path: path, kind: "missing", node: node, missing: missing}
		}
		if node.rejectUndeclared {
			for name := range object {
				if _, declared := node.properties[name]; !declared {
					// The submitted name is deliberately not stored or printed.
					return &argumentProblem{path: path, kind: "undeclared", node: node}
				}
			}
		}
		for _, name := range node.names {
			if child, present := object[name]; present {
				if problem := node.properties[name].firstProblem(child, argumentFieldPath(path, name)); problem != nil {
					return problem
				}
			}
		}
	}
	if array, ok := value.([]any); ok && node.items != nil {
		for index, child := range array {
			if problem := node.items.firstProblem(child, fmt.Sprintf("%s[%d]", path, index)); problem != nil {
				return problem
			}
		}
	}
	return nil
}

func explainArgumentProblem(original error, problem *argumentProblem) error {
	switch problem.kind {
	case "constraint":
		if problem.path != "" {
			return fieldDiagnostic(problem.path, describeSchemaField(problem.node.declared))
		}
	case "missing":
		if problem.path != "" {
			field := argumentFieldPath(problem.path, problem.missing[0])
			return &Diagnostic{Code: "invalid_arguments", Message: field + " is required.", Action: "Add the required field and call again. No request was sent.", Details: map[string]any{"field": field}}
		}
		// Keep the existing top-level aggregate missing-field contract.
		suffix := " is required."
		action := "Add the required field and call again. No request was sent."
		if len(problem.missing) > 1 {
			suffix = " are required."
			action = "Add the required fields and call again. No request was sent."
		}
		return &Diagnostic{Code: "invalid_arguments", Message: strings.Join(problem.missing, ", ") + suffix, Action: action, Details: map[string]any{"field": problem.missing[0], "missing": problem.missing}}
	case "undeclared":
		if problem.path != "" {
			action := "Remove the undeclared field and call again. No request was sent."
			if len(problem.node.names) > 0 {
				action = "Use only the declared fields in " + problem.path + ": " + strings.Join(problem.node.names, ", ") + ". No request was sent."
			}
			return &Diagnostic{Code: "invalid_arguments", Message: problem.path + " has an undeclared field.", Action: action, Details: map[string]any{"field": problem.path}}
		}
		action := "Use only the fields in this tool's input schema. No request was sent."
		if len(problem.node.names) > 0 {
			action = "This tool takes only: " + strings.Join(problem.node.names, ", ") + ", plus project and as_worker where its schema lists them. No request was sent."
		}
		return &Diagnostic{Code: "invalid_arguments", Message: "An undeclared field was sent.", Action: action, Details: map[string]any{"reason": "undeclared_field"}}
	}
	return original
}

// describeSchemaField states one declared property's constraints in words.
func describeSchemaField(p map[string]any) string {
	kind, _ := p["type"].(string)
	article := "a"
	if kind == "integer" || kind == "object" || kind == "array" {
		article = "an"
	}
	parts := []string{}
	switch kind {
	case "integer", "number":
		min, hasMin := p["minimum"]
		max, hasMax := p["maximum"]
		switch {
		case hasMin && hasMax:
			parts = append(parts, fmt.Sprintf("%s %s from %v through %v", article, kind, min, max))
		case hasMin:
			parts = append(parts, fmt.Sprintf("%s %s of at least %v", article, kind, min))
		case hasMax:
			parts = append(parts, fmt.Sprintf("%s %s of at most %v", article, kind, max))
		default:
			parts = append(parts, article+" "+kind)
		}
	case "":
		parts = append(parts, "a valid value")
	default:
		parts = append(parts, article+" "+kind)
	}
	if values, ok := p["enum"].([]string); ok {
		parts = append(parts, "one of "+strings.Join(values, ", "))
	}
	if pattern, ok := p["pattern"].(string); ok {
		parts = append(parts, "matching "+pattern)
	}
	minLength, hasMinLength := p["minLength"]
	maxLength, hasMaxLength := p["maxLength"]
	if hasMinLength && hasMaxLength && fmt.Sprint(minLength) == fmt.Sprint(maxLength) {
		parts = append(parts, fmt.Sprintf("exactly %v characters long", minLength))
	} else if hasMinLength && hasMaxLength {
		parts = append(parts, fmt.Sprintf("from %v through %v characters long", minLength, maxLength))
	} else if hasMinLength {
		parts = append(parts, fmt.Sprintf("at least %v characters long", minLength))
	} else if hasMaxLength {
		parts = append(parts, fmt.Sprintf("at most %v characters long", maxLength))
	}
	if kind == "array" {
		minItems, hasMin := p["minItems"]
		maxItems, hasMax := p["maxItems"]
		switch {
		case hasMin && hasMax && fmt.Sprint(minItems) == fmt.Sprint(maxItems):
			parts = append(parts, fmt.Sprintf("with exactly %v %s", minItems, schemaItemNoun(minItems)))
		case hasMin && hasMax:
			parts = append(parts, fmt.Sprintf("with %v through %v items", minItems, maxItems))
		case hasMin:
			parts = append(parts, fmt.Sprintf("with at least %v %s", minItems, schemaItemNoun(minItems)))
		case hasMax:
			parts = append(parts, fmt.Sprintf("with at most %v items", maxItems))
		}
	}
	return strings.Join(parts, ", ")
}

func schemaItemNoun(count any) string {
	if fmt.Sprint(count) == "1" {
		return "item"
	}
	return "items"
}
