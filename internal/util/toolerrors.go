// toolerrors.go - rewrite JSON-schema validation failures into actionable
// model-facing errors.
//
// ADK validates raw tool arguments against the inferred schema before the
// handler runs. The raw jsonschema-go errors are technically correct but
// tell a model little about how to recover, e.g.:
//
//	validating /: unexpected additional properties ["status"]
//	validating /properties/tags: type: [...] has type "string",
//	want one of "null, array"
//
// The wrapper below sits around every NewDocTool tool and rewrites those two
// failure shapes using the tool's own Declaration (name, fields, property
// types), so the guidance stays generic and cannot drift from the schema.
package util

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"
)

// schemaRunnableTool is ADK's structural runnable-tool surface (the same
// shape confirmationTool in the ADK tool package wraps).
type schemaRunnableTool interface {
	tool.Tool
	Declaration() *genai.FunctionDeclaration
	Run(ctx agent.Context, args any) (map[string]any, error)
}

// errorRewritingTool wraps a runnable tool and rewrites schema validation
// errors returned by Run into action-oriented messages.
type errorRewritingTool struct {
	inner schemaRunnableTool
}

func (t *errorRewritingTool) Name() string        { return t.inner.Name() }
func (t *errorRewritingTool) Description() string { return t.inner.Description() }
func (t *errorRewritingTool) IsLongRunning() bool { return t.inner.IsLongRunning() }
func (t *errorRewritingTool) Declaration() *genai.FunctionDeclaration {
	return t.inner.Declaration()
}

// ProcessRequest forwards to the inner tool when it implements
// ProcessRequest, then ensures the wrapper (not the inner tool) is what the
// LLM request carries, mirroring ADK's confirmationTool.
func (t *errorRewritingTool) ProcessRequest(ctx agent.Context, req *model.LLMRequest) error {
	if rp, ok := t.inner.(interface {
		ProcessRequest(ctx agent.Context, req *model.LLMRequest) error
	}); ok {
		_, existedBefore := req.Tools[t.Name()]
		if err := rp.ProcessRequest(ctx, req); err != nil {
			return err
		}
		if !existedBefore && req.Tools != nil && req.Tools[t.Name()] != nil {
			req.Tools[t.Name()] = t
			return nil
		}
	}
	return toolutils.PackTool(req, t)
}

func (t *errorRewritingTool) Run(ctx agent.Context, args any) (map[string]any, error) {
	result, err := t.inner.Run(ctx, args)
	if err == nil {
		return result, nil
	}
	if rewritten := rewriteSchemaError(t.Declaration(), err); rewritten != nil {
		return result, rewritten
	}
	return result, err
}

// wrapToolErrors returns a tool whose Run rewrites schema validation errors
// when the inner tool exposes the runnable surface; otherwise it is returned
// unchanged.
func wrapToolErrors(t tool.Tool) tool.Tool {
	rt, ok := t.(schemaRunnableTool)
	if !ok {
		return t
	}
	return &errorRewritingTool{inner: rt}
}

var (
	additionalPropsRe = regexp.MustCompile(`unexpected additional properties \[([^\]]*)\]`)
	propertyPathRe    = regexp.MustCompile(`/properties/([^/:]+)`)
	gotTypeRe         = regexp.MustCompile(`has type "([^"]+)"`)
	quotedFieldRe     = regexp.MustCompile(`"([^"]*)"`)
)

// rewriteSchemaError rewrites known schema-validation error shapes using the
// tool declaration. It returns nil when the error is not one of the shapes
// (handler errors and unrelated validation failures pass through untouched).
func rewriteSchemaError(decl *genai.FunctionDeclaration, err error) error {
	if decl == nil || err == nil {
		return nil
	}
	msg := err.Error()

	if m := additionalPropsRe.FindStringSubmatch(msg); m != nil {
		unknown := parseBracketedFields(m[1])
		if len(unknown) > 0 {
			return fmt.Errorf("%s", rewriteUnknownFields(decl, unknown))
		}
	}

	if field, got, ok := parseTypeMismatch(msg); ok {
		prop := lookupDeclarationProperty(decl, field)
		if prop == nil {
			return fmt.Errorf("%s has the wrong type (got %s). Check the parameter type in the tool schema.", field, got)
		}
		if hasSchemaType(prop, "array") || prop.Items != nil {
			elemDesc := "a JSON array"
			if prop.Items != nil && hasSchemaType(prop.Items, "string") {
				elemDesc = "a JSON array of strings"
			}
			return fmt.Errorf("%s must be %s, e.g. [\"a\",\"b\"]. Do not send a stringified array.", field, elemDesc)
		}
		return fmt.Errorf("%s must be %s (got %s).", field, describeSchemaType(prop), got)
	}

	return nil
}

func rewriteUnknownFields(decl *genai.FunctionDeclaration, unknown []string) string {
	name := decl.Name
	if name == "" {
		name = "tool"
	}
	sort.Strings(unknown)
	quoted := make([]string, len(unknown))
	for i, u := range unknown {
		quoted[i] = strconv.Quote(u)
	}
	var b strings.Builder
	if len(unknown) == 1 {
		fmt.Fprintf(&b, "%s has no field %s.", name, quoted[0])
	} else {
		fmt.Fprintf(&b, "%s has no such fields: %s.", name, strings.Join(quoted, ", "))
	}
	fmt.Fprintf(&b, " Unknown field(s): %s.", strings.Join(unknown, ", "))
	if valid := declarationFieldNames(decl); len(valid) > 0 {
		fmt.Fprintf(&b, " Valid fields: %s.", strings.Join(valid, ", "))
	}
	return b.String()
}

func parseBracketedFields(raw string) []string {
	if quoted := quotedFieldRe.FindAllStringSubmatch(raw, -1); len(quoted) > 0 {
		out := make([]string, 0, len(quoted))
		seen := make(map[string]bool)
		for _, m := range quoted {
			if m[1] != "" && !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
		return out
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool)
	for _, p := range parts {
		p = strings.TrimSpace(strings.Trim(p, `"'`))
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func parseTypeMismatch(msg string) (field, got string, ok bool) {
	fm := propertyPathRe.FindStringSubmatch(msg)
	if fm == nil {
		return "", "", false
	}
	gm := gotTypeRe.FindStringSubmatch(msg)
	if gm == nil {
		return "", "", false
	}
	field = strings.ReplaceAll(strings.ReplaceAll(fm[1], "~1", "/"), "~0", "~")
	return field, gm[1], true
}

func declarationSchema(decl *genai.FunctionDeclaration) *jsonschema.Schema {
	if decl == nil || decl.ParametersJsonSchema == nil {
		return nil
	}
	switch s := decl.ParametersJsonSchema.(type) {
	case *jsonschema.Schema:
		return s
	case jsonschema.Schema:
		return &s
	case map[string]any:
		if b, err := json.Marshal(s); err == nil {
			var out jsonschema.Schema
			if err := json.Unmarshal(b, &out); err == nil {
				return &out
			}
		}
	}
	return nil
}

func lookupDeclarationProperty(decl *genai.FunctionDeclaration, name string) *jsonschema.Schema {
	schema := declarationSchema(decl)
	if schema == nil || schema.Properties == nil {
		return nil
	}
	return schema.Properties[name]
}

func declarationFieldNames(decl *genai.FunctionDeclaration) []string {
	schema := declarationSchema(decl)
	if schema == nil || len(schema.Properties) == 0 {
		return nil
	}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func hasSchemaType(schema *jsonschema.Schema, want string) bool {
	if schema == nil {
		return false
	}
	if schema.Type == want {
		return true
	}
	for _, typ := range schema.Types {
		if typ == want {
			return true
		}
	}
	return false
}

func describeSchemaType(schema *jsonschema.Schema) string {
	if schema == nil {
		return "a different type"
	}
	if hasSchemaType(schema, "array") || schema.Items != nil {
		if schema.Items != nil && hasSchemaType(schema.Items, "string") {
			return "a JSON array of strings"
		}
		return "a JSON array"
	}
	var types []string
	if schema.Type != "" {
		types = []string{schema.Type}
	} else {
		types = schema.Types
	}
	for _, typ := range types {
		switch typ {
		case "string":
			return "a string"
		case "number":
			return "a number"
		case "integer":
			return "an integer"
		case "boolean":
			return "a boolean"
		case "object":
			return "an object"
		}
	}
	return "a different type"
}
