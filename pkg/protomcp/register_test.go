package protomcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/descriptorpb"
)

// TestMustParseSchemaValid verifies a well-formed JSON Schema is parsed
// into a non-nil *jsonschema.Schema with the expected top-level
// properties.
func TestMustParseSchemaValid(t *testing.T) {
	src := `{
		"type": "object",
		"properties": {
			"name": {"type": "string"}
		},
		"required": ["name"]
	}`
	got := MustParseSchema(src)
	if got == nil {
		t.Fatalf("expected non-nil schema")
	}
	if got.Type != "object" {
		t.Fatalf("Type = %q, want %q", got.Type, "object")
	}
	if len(got.Required) != 1 || got.Required[0] != "name" {
		t.Fatalf("Required = %v, want [name]", got.Required)
	}
	if _, ok := got.Properties["name"]; !ok {
		t.Fatalf("expected properties.name to be present")
	}
}

// TestMustParseSchemaPanicsOnInvalid verifies MustParseSchema panics
// when given non-JSON input, mirroring the contract for generated code.
func TestMustParseSchemaPanicsOnInvalid(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic, got none")
		}
	}()
	_ = MustParseSchema("this is not json")
}

func TestToolValidationDelegatedToRPC(t *testing.T) {
	ctx := context.Background()
	server := New("validation", "1")
	var calls atomic.Int32
	server.AddTool(&mcp.Tool{Name: "check", InputSchema: MustParseSchema(`{"type":"object","properties":{"name":{"type":"string","maxLength":1,"default":"defaulted"}},"required":["name"]}`), OutputSchema: MustParseSchema(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)},
		func(ctx context.Context, req *mcp.CallToolRequest, raw json.RawMessage) (*mcp.CallToolResult, any, error) {
			var in descriptorpb.FieldDescriptorProto
			if err := server.UnmarshalProto(raw, &in); err != nil {
				return server.FinishToolCall(ctx, req, nil, nil, err)
			}
			calls.Add(1)
			if in.GetName() == "rejected" {
				return server.FinishToolCall(ctx, req, nil, nil, status.Error(codes.InvalidArgument, "upstream validation"))
			}
			if in.GetName() == "badoutput" {
				return &mcp.CallToolResult{}, map[string]any{"ok": "wrong type"}, nil
			}
			if in.GetName() == "defaulted" {
				t.Error("input schema default was applied")
			}
			return &mcp.CallToolResult{}, map[string]any{"ok": true}, nil
		})
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ss, err := server.SDK().Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(listed.Tools[0].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"maxLength":1`) {
		t.Fatal("advertised schema lost constraints")
	}
	for _, tc := range []struct {
		name                           string
		args                           map[string]any
		upstream, toolError, wireError bool
	}{
		{"length", map[string]any{"name": "long"}, true, false, false},
		{"required", map[string]any{}, true, false, false},
		{"type", map[string]any{"name": 123}, false, true, false},
		{"unknown", map[string]any{"unknown": true}, false, true, false},
		{"upstream_error", map[string]any{"name": "rejected"}, true, true, false},
		{"output", map[string]any{"name": "badoutput"}, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: "check", Arguments: tc.args})
			if (callErr != nil) != tc.wireError {
				t.Fatalf("unexpected protocol error: %v", callErr)
			}
			if !tc.wireError && (result == nil || result.IsError != tc.toolError) {
				t.Fatalf("unexpected result: %+v", result)
			}
			if (calls.Load() > before) != tc.upstream {
				t.Fatal("unexpected upstream invocation")
			}
		})
	}
}

func TestOptionalToolInputValidation(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			ctx := context.Background()
			server := New("optional", "1", WithToolInputValidation(!enabled), WithToolInputValidation(enabled))
			var calls atomic.Int32
			server.AddTool(&mcp.Tool{Name: "check", InputSchema: MustParseSchema(`{"type":"object","properties":{"name":{"type":"string","maxLength":1},"number":{"type":"integer","default":7}},"required":["name"]}`)}, func(_ context.Context, _ *mcp.CallToolRequest, raw json.RawMessage) (*mcp.CallToolResult, any, error) {
				var in descriptorpb.FieldDescriptorProto
				if err := server.UnmarshalProto(raw, &in); err != nil {
					return nil, nil, err
				}
				calls.Add(1)
				if enabled && in.GetNumber() != 7 {
					t.Error("enabled mode did not apply defaults")
				}
				if !enabled && in.GetNumber() != 0 {
					t.Error("disabled mode applied defaults")
				}
				return &mcp.CallToolResult{}, nil, nil
			})
			ct, st := mcp.NewInMemoryTransports()
			ss, err := server.SDK().Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			session, err := client.Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			for _, args := range []map[string]any{{"name": "long"}, {}, {"name": "x"}} {
				before := calls.Load()
				rejected := enabled && args["name"] != "x"
				result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: "check", Arguments: args})
				if callErr != nil || result.IsError != rejected {
					t.Fatalf("unexpected result: %v %v", result, callErr)
				}
				if (calls.Load() == before) != rejected {
					t.Fatal("unexpected handler invocation")
				}
			}
		})
	}
}
