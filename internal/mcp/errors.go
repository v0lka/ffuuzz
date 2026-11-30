package mcp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/operations"
)

type toolBoundaryKey struct{}

// SDK validation and lookup failures share the application's safe output boundary.
func publicErrors(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
		entered := false
		if method == "tools/call" {
			ctx = context.WithValue(ctx, toolBoundaryKey{}, &entered)
		}
		result, err := next(ctx, method, request)
		if err != nil {
			// Preserve protocol codes, but never reflect input names, URIs or data.
			var wire *jsonrpc.Error
			if errors.As(err, &wire) {
				return nil, &jsonrpc.Error{Code: wire.Code, Message: "MCP request could not be completed"}
			}
			return nil, operations.PublicError(err)
		}
		tool, ok := result.(*sdk.CallToolResult)
		if !ok || tool == nil || !tool.IsError {
			return result, nil
		}
		if !entered {
			return publicToolError("INVALID_ARGUMENTS", "invalid tool arguments"), nil
		}
		// Application errors stay recognizable while their whole envelope is bounded.
		data, encodeErr := json.Marshal(tool)
		if encodeErr != nil || len(data) > operations.MaxOutputBytes {
			return publicToolError("OUTPUT_TOO_LARGE", "error response exceeds limit"), nil
		}
		return result, nil
	}
}

func publicToolError(code, message string) *sdk.CallToolResult {
	result := &sdk.CallToolResult{}
	result.SetError(operations.Fail(code, message, operations.KindInvalid))
	return result
}
