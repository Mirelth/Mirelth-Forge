package tools

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// toolParamSchema is the subset of JSON Schema used for pre-execution argument
// validation. It deliberately covers only the constructs emitted by Forge's
// built-in tool parameters: object/array/primitive types, required fields,
// enums, nested properties and oneOf alternatives for item types.
type toolParamSchema struct {
	Type                 string                     `json:"type"`
	Description          string                     `json:"description"`
	Enum                 []any                      `json:"enum"`
	Properties           map[string]toolParamSchema `json:"properties"`
	Required             []string                   `json:"required"`
	Items                *toolParamSchema           `json:"items"`
	OneOf                []toolParamSchema          `json:"oneOf"`
	AdditionalProperties json.RawMessage            `json:"additionalProperties"`
	Minimum              *float64                   `json:"minimum"`
	Maximum              *float64                   `json:"maximum"`
	MinLength            *int                       `json:"minLength"`
	MaxLength            *int                       `json:"maxLength"`
	Pattern              string                     `json:"pattern"`
}

type argSchemaIssue struct {
	field    string
	expected string
	actual   string
	example  string
	message  string
}

var paramExampleHints = map[string]any{
	"path":      "path/to/file.go",
	"old_str":   "old text line",
	"new_str":   "new text line",
	"content":   "file content",
	"patch":     "*** Begin Patch\n*** Update File: path/to/file.go\n@@\n-old line\n+new line\n*** End Patch",
	"command":   "ls -la",
	"query":     "search keywords",
	"url":       "https://example.com",
	"pattern":   "func main",
	"task":      "描述要调研的问题、范围与期望输出",
	"role":      "explorer",
	"prompt":    "任务提示词",
	"schedule":  "*/5 * * * *",
	"id":        "bg-1",
	"window":    "terminal",
	"text":      "hello",
	"code":      "console.log(1)",
	"language":  "javascript",
	"name":      "my-skill",
	"action":    "set",
	"direction": "down",
	"key":       "enter",
	"label":     "Plan A",
	"summary":   "step summary",
	"reason":    "reason",
	"question":  "What should I clarify?",
	"message":   "message",
	"items":     []any{map[string]any{"content": "todo item", "status": "pending"}},
}

// validateToolArguments checks arguments against the tool's JSON Schema and
// returns a corrective, model-facing message (field name, expected type and
// example) when a required field is missing, a value has the wrong type, or a
// value is outside its enum. It returns "" when the arguments pass or the
// schema cannot be interpreted.
func validateToolArguments(toolName string, schemaRaw json.RawMessage, args map[string]any) string {
	if len(schemaRaw) == 0 {
		return ""
	}
	var schema toolParamSchema
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		return ""
	}
	if schema.Type != "" && schema.Type != "object" {
		return ""
	}
	if schema.Type == "" && len(schema.Properties) == 0 && len(schema.Required) == 0 && len(schema.OneOf) == 0 {
		return ""
	}
	issues := validateSchemaValue("", args, schema, true)
	if len(issues) == 0 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "工具 %s 参数校验失败（执行前拦截，未执行）：", toolName)
	for _, issue := range issues {
		sb.WriteString("\n- ")
		switch issue.message {
		case "required":
			fmt.Fprintf(&sb, "缺少 %s 参数（必填字段 %q：期望类型 %s；示例：%s）", issue.field, issue.field, issue.expected, issue.example)
		case "type":
			fmt.Fprintf(&sb, "字段 %q 类型错误：期望 %s，实际为 %s；示例：%s", issue.field, issue.expected, issue.actual, issue.example)
		case "enum":
			fmt.Fprintf(&sb, "字段 %q 取值非法：期望为 %s 之一，实际为 %s；示例：%s", issue.field, issue.expected, issue.actual, issue.example)
		case "unknown":
			fmt.Fprintf(&sb, "未知参数 %q（%s）；允许的字段：%s", issue.field, issue.expected, issue.actual)
		case "minimum", "maximum", "minLength", "maxLength", "pattern", "oneOf":
			fmt.Fprintf(&sb, "字段 %q %s（实际为 %s）", issue.field, issue.expected, issue.actual)
		default:
			fmt.Fprintf(&sb, "字段 %q %s；示例：%s", issue.field, issue.expected, issue.example)
		}
	}
	sb.WriteString("\n请按字段名、期望类型与示例修正参数后重新调用。")
	return sb.String()
}

func validateSchemaValue(path string, value any, schema toolParamSchema, root bool) []argSchemaIssue {
	var issues []argSchemaIssue

	if schema.Type == "" && len(schema.Properties) > 0 {
		schema.Type = "object"
	}
	if schema.Type == "object" || (root && len(schema.Properties) > 0) {
		obj, ok := value.(map[string]any)
		if !ok {
			if value == nil && path == "" {
				obj = map[string]any{}
			} else if !root {
				return append(issues, typeIssue(path, schema.Type, value, schema))
			} else {
				return append(issues, typeIssue(pathOrRoot(path), "object", value, schema))
			}
		}
		for _, req := range schema.Required {
			v, present := obj[req]
			if !present {
				fieldPath := joinFieldPath(path, req)
				prop, hasProp := schema.Properties[req]
				expected := "value"
				if hasProp {
					expected = expectedTypeLabel(prop)
				}
				issues = append(issues, argSchemaIssue{
					field:    fieldPath,
					expected: expected,
					example:  exampleForField(req, prop),
					message:  "required",
				})
				continue
			}
			if v == nil {
				fieldPath := joinFieldPath(path, req)
				prop := schema.Properties[req]
				issues = append(issues, typeIssue(fieldPath, expectedTypeLabel(prop), nil, prop))
			}
		}
		keys := make([]string, 0, len(schema.Properties))
		for k := range schema.Properties {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		// Extra/unknown keys: honour additionalProperties:false (and schema
		// form) so misspelled arguments like file_path/replaceAll are rejected
		// before execution instead of being silently ignored.
		extraKeys := make([]string, 0)
		for k := range obj {
			if _, known := schema.Properties[k]; !known {
				extraKeys = append(extraKeys, k)
			}
		}
		sort.Strings(extraKeys)
		rawAP := strings.TrimSpace(string(schema.AdditionalProperties))
		switch {
		case rawAP == "false":
			allowed := strings.Join(keys, ", ")
			for _, k := range extraKeys {
				issues = append(issues, argSchemaIssue{
					field:    joinFieldPath(path, k),
					expected: "不允许未知参数",
					actual:   allowed,
					message:  "unknown",
				})
			}
		case rawAP != "" && rawAP != "true" && rawAP != "null":
			var apSchema toolParamSchema
			if err := json.Unmarshal(schema.AdditionalProperties, &apSchema); err == nil {
				for _, k := range extraKeys {
					v := obj[k]
					if v == nil {
						continue
					}
					issues = append(issues, validateSchemaValue(joinFieldPath(path, k), v, apSchema, false)...)
				}
			}
		}
		for _, k := range keys {
			v, present := obj[k]
			if !present || v == nil {
				continue
			}
			issues = append(issues, validateSchemaValue(joinFieldPath(path, k), v, schema.Properties[k], false)...)
		}
		return issues
	}

	if schema.Type == "" && len(schema.OneOf) > 0 {
		// Strict oneOf: exactly one alternative must match AND validate cleanly.
		field := pathOrRoot(path)
		matched := -1
		var firstIssues []argSchemaIssue
		for i := range schema.OneOf {
			altIssues := validateSchemaValue(field, value, schema.OneOf[i], false)
			if len(altIssues) == 0 {
				if matched >= 0 {
					issues = append(issues, argSchemaIssue{
						field:    field,
						expected: "oneOf 只能匹配一个分支，但多个分支同时匹配",
						actual:   describeValue(value),
						example:  exampleForSchema(fieldName(field), schema.OneOf[matched]),
						message:  "oneOf",
					})
					return issues
				}
				matched = i
			} else if firstIssues == nil {
				firstIssues = altIssues
			}
		}
		if matched >= 0 {
			return issues
		}
		if len(firstIssues) > 0 {
			onlyType := true
			for _, fi := range firstIssues {
				if fi.message != "type" {
					onlyType = false
					break
				}
			}
			if !onlyType {
				return append(issues, firstIssues...)
			}
		}
		issues = append(issues, argSchemaIssue{
			field:    field,
			expected: expectedTypeLabel(schema),
			actual:   describeValue(value),
			example:  exampleForSchema(fieldName(field), schema.OneOf[0]),
			message:  "type",
		})
		return issues
	}

	if !matchesSchemaType(value, schema.Type) {
		if path == "" {
			path = "arguments"
		}
		return append(issues, typeIssue(path, schema.Type, value, schema))
	}
	if len(schema.Enum) > 0 {
		matched := false
		for _, allowed := range schema.Enum {
			if valuesEqual(value, allowed) {
				matched = true
				break
			}
		}
		if !matched {
			field := path
			if field == "" {
				field = "value"
			}
			issues = append(issues, argSchemaIssue{
				field:    field,
				expected: enumLabel(schema.Enum),
				actual:   describeValue(value),
				example:  exampleForSchema(fieldName(field), schema),
				message:  "enum",
			})
		}
	}

	if isNumber(value) {
		if f, ok := toFloat(value); ok {
			if schema.Minimum != nil && f < *schema.Minimum {
				issues = append(issues, argSchemaIssue{
					field: pathOrRoot(path), expected: fmt.Sprintf("必须 >= %v", *schema.Minimum),
					actual: describeValue(value), message: "minimum",
				})
			}
			if schema.Maximum != nil && f > *schema.Maximum {
				issues = append(issues, argSchemaIssue{
					field: pathOrRoot(path), expected: fmt.Sprintf("必须 <= %v", *schema.Maximum),
					actual: describeValue(value), message: "maximum",
				})
			}
		}
	}
	if str, ok := value.(string); ok {
		n := utf8.RuneCountInString(str)
		if schema.MinLength != nil && n < *schema.MinLength {
			issues = append(issues, argSchemaIssue{
				field: pathOrRoot(path), expected: fmt.Sprintf("长度必须 >= %d", *schema.MinLength),
				actual: fmt.Sprintf("%d", n), message: "minLength",
			})
		}
		if schema.MaxLength != nil && n > *schema.MaxLength {
			issues = append(issues, argSchemaIssue{
				field: pathOrRoot(path), expected: fmt.Sprintf("长度必须 <= %d", *schema.MaxLength),
				actual: fmt.Sprintf("%d", n), message: "maxLength",
			})
		}
		if schema.Pattern != "" {
			if re, err := regexp.Compile(schema.Pattern); err == nil && !re.MatchString(str) {
				issues = append(issues, argSchemaIssue{
					field: pathOrRoot(path), expected: "必须匹配正则 " + schema.Pattern,
					actual: describeValue(value), message: "pattern",
				})
			}
		}
	}

	switch schema.Type {
	case "array":
		items := reflect.ValueOf(value)
		for i := 0; i < items.Len(); i++ {
			item := items.Index(i).Interface()
			itemPath := fmt.Sprintf("%s[%d]", pathOrRoot(path), i)
			if len(schema.OneOf) > 0 && !matchesAnySchemaType(item, schema.OneOf) {
				var types []string
				for _, alt := range schema.OneOf {
					if t := expectedTypeLabel(alt); t != "" && t != "value" {
						types = append(types, t)
					}
				}
				itemSchema := toolParamSchema{}
				if schema.Items != nil {
					itemSchema = *schema.Items
				}
				issues = append(issues, argSchemaIssue{
					field:    itemPath,
					expected: strings.Join(types, " | "),
					actual:   describeValue(item),
					example:  exampleForSchema(fieldName(path), itemSchema),
					message:  "type",
				})
				continue
			}
			if schema.Items != nil {
				issues = append(issues, validateSchemaValue(itemPath, item, *schema.Items, false)...)
			}
		}
	}
	return issues
}

func typeIssue(field, expected string, value any, schema toolParamSchema) argSchemaIssue {
	if expected == "" {
		expected = "value"
	}
	return argSchemaIssue{
		field:    field,
		expected: expected,
		actual:   describeValue(value),
		example:  exampleForSchema(fieldName(field), schema),
		message:  "type",
	}
}

func joinFieldPath(prefix, field string) string {
	if prefix == "" {
		return field
	}
	return prefix + "." + field
}

func pathOrRoot(path string) string {
	if path == "" {
		return "arguments"
	}
	return path
}

func fieldName(path string) string {
	// Strip trailing array indices so "tags[1]" reports the root field "tags"
	// and nested paths like "rows[0].tags[2]" report "tags".
	for strings.HasSuffix(path, "]") {
		idx := strings.LastIndexByte(path, '[')
		if idx < 0 {
			path = strings.TrimSuffix(path, "]")
			continue
		}
		path = path[:idx]
	}
	if idx := strings.LastIndexByte(path, '.'); idx >= 0 {
		return path[idx+1:]
	}
	return path
}

func expectedTypeLabel(schema toolParamSchema) string {
	if schema.Type != "" {
		return schema.Type
	}
	if len(schema.Properties) > 0 {
		return "object"
	}
	if len(schema.OneOf) > 0 {
		var types []string
		for _, alt := range schema.OneOf {
			if t := expectedTypeLabel(alt); t != "" {
				types = append(types, t)
			}
		}
		if len(types) > 0 {
			return strings.Join(types, " | ")
		}
	}
	if len(schema.Enum) > 0 {
		return "string"
	}
	return "value"
}

func matchesAnySchemaType(value any, alternatives []toolParamSchema) bool {
	for _, alt := range alternatives {
		if matchesSchemaType(value, expectedTypeLabel(alt)) {
			return true
		}
	}
	return false
}

func matchesSchemaType(value any, typ string) bool {
	switch typ {
	case "", "any", "value":
		return true
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	case "integer":
		return isNumber(value) && isIntegral(value)
	case "number":
		return isNumber(value)
	case "array":
		if value == nil {
			return false
		}
		rv := reflect.ValueOf(value)
		return rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array
	case "object":
		_, ok := value.(map[string]any)
		return ok
	default:
		return true
	}
}

func isNumber(value any) bool {
	switch n := value.(type) {
	case float64:
		return !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		return !math.IsNaN(float64(n)) && !math.IsInf(float64(n), 0)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case json.Number:
		_, err := n.Float64()
		return err == nil
	}
	return false
}

func isIntegral(value any) bool {
	switch n := value.(type) {
	case float64:
		return math.Trunc(n) == n
	case float32:
		return math.Trunc(float64(n)) == float64(n)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case json.Number:
		_, err := n.Int64()
		return err == nil
	}
	return false
}

func valuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if isNumber(a) && isNumber(b) {
		af, _ := toFloat(a)
		bf, _ := toFloat(b)
		return af == bf
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func enumLabel(values []any) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, quoteExampleValue(v))
	}
	return strings.Join(parts, " | ")
}

func describeValue(value any) string {
	if value == nil {
		return "null"
	}
	switch v := value.(type) {
	case string:
		if trunc, ok := truncateExampleString(v, 40); ok {
			return "string（" + quoteExampleValue(trunc) + "）"
		}
		return "string（" + quoteExampleValue(v) + "）"
	case bool:
		return fmt.Sprintf("boolean（%t）", v)
	case float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number:
		if isIntegral(v) {
			if f, ok := toFloat(v); ok {
				return fmt.Sprintf("integer（%s）", strconv.FormatFloat(f, 'f', -1, 64))
			}
		}
		if f, ok := toFloat(v); ok {
			return fmt.Sprintf("number（%s）", strconv.FormatFloat(f, 'f', -1, 64))
		}
		return "number"
	case []any:
		return fmt.Sprintf("array（%d 项）", len(v))
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

func truncateExampleString(s string, maxRunes int) (string, bool) {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s, false
	}
	return string(r[:maxRunes]) + "…", true
}

func exampleForField(name string, schema toolParamSchema) string {
	return exampleForSchema(name, schema)
}

func exampleForSchema(name string, schema toolParamSchema) string {
	value := exampleValue(name, schema)
	encoded, err := json.Marshal(value)
	if err != nil {
		encoded = []byte(`"..."`)
	}
	if name == "" {
		name = "field"
	}
	return fmt.Sprintf(`{%s:%s}`, quoteExampleValue(name), encoded)
}

func exampleValue(name string, schema toolParamSchema) any {
	if len(schema.Enum) > 0 {
		return schema.Enum[0]
	}
	if hint, ok := paramExampleHints[name]; ok {
		if matchesSchemaType(hint, schema.Type) || schema.Type == "" || schema.Type == "value" {
			return hint
		}
	}
	switch schema.Type {
	case "string":
		return "example"
	case "integer":
		return 1
	case "number":
		return 1.5
	case "boolean":
		return true
	case "array":
		if schema.Items != nil {
			if item := exampleValue(name, *schema.Items); item != nil {
				return []any{item}
			}
		}
		return []any{}
	case "object":
		obj := map[string]any{}
		for _, req := range schema.Required {
			prop := schema.Properties[req]
			obj[req] = exampleValue(req, prop)
		}
		if len(obj) == 0 && name != "" {
			obj["example"] = "value"
		}
		return obj
	default:
		return "example"
	}
}

func quoteExampleValue(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%q", fmt.Sprint(v))
	}
	return string(b)
}
