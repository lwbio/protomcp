package protomcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/google/jsonschema-go/jsonschema"
)

// MustParseSchema unmarshals src into a *jsonschema.Schema and panics
// on error. Intended for package-level init in generated code where
// src is a compile-time constant.
func MustParseSchema(src string) *jsonschema.Schema {
	s := &jsonschema.Schema{}
	if err := json.Unmarshal([]byte(src), s); err != nil {
		panic(fmt.Sprintf("protomcp: parse schema: %v", err))
	}
	return s
}

// BoolPtr returns a pointer to v.
func BoolPtr(v bool) *bool { return &v }

// AddTool registers generated handlers with optional SDK input validation.
// By default, ProtoJSON decoding remains in the handler and field validation
// belongs to the upstream RPC. Output validation is always retained.
func (s *Server) AddTool(tool *mcp.Tool, handler mcp.ToolHandlerFor[json.RawMessage, any]) {
	if s.validateToolInput {
		mcp.AddTool(s.SDK(), tool, handler)
		return
	}

	output, err := resolveOutputSchema(tool.OutputSchema)
	if err != nil {
		panic(fmt.Errorf("protomcp: tool %s output schema: %w", tool.Name, err))
	}
	s.SDK().AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		raw := req.Params.Arguments
		if len(raw) == 0 {
			raw = json.RawMessage(`{}`)
		}
		result, out, err := handler(ctx, req, raw)
		if err != nil {
			var wireErr *jsonrpc.Error
			if errors.As(err, &wireErr) {
				return nil, err
			}
			failure := &mcp.CallToolResult{}
			failure.SetError(err)
			return failure, nil
		}
		if result == nil {
			result = &mcp.CallToolResult{}
		}
		if result.IsError || out == nil {
			return result, nil
		}
		encoded, err := validateToolOutput(out, output)
		if err != nil {
			return nil, err
		}
		result.StructuredContent = encoded
		if result.Content == nil {
			result.Content = []mcp.Content{&mcp.TextContent{Text: string(encoded)}}
		}
		return result, nil
	})
}
func resolveOutputSchema(schema any) (*jsonschema.Resolved, error) {
	if schema == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var parsed jsonschema.Schema
	if err = json.Unmarshal(encoded, &parsed); err != nil {
		return nil, err
	}
	return parsed.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
}
func validateToolOutput(out any, schema *jsonschema.Resolved) (json.RawMessage, error) {
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshaling output: %w", err)
	}
	if schema == nil {
		return encoded, nil
	}
	var value any
	if err = json.Unmarshal(encoded, &value); err != nil {
		return nil, err
	}
	if err = schema.ApplyDefaults(&value); err != nil {
		return nil, fmt.Errorf("applying output defaults: %w", err)
	}
	if err = schema.Validate(value); err != nil {
		return nil, fmt.Errorf("validating tool output: %w", err)
	}
	return json.Marshal(value)
}
