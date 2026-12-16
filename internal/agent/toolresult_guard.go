package agent

import (
	"encoding/json"
	"fmt"
	"reflect"

	hctx "amurru/hakase/internal/context"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
)

// ToolResultGuard is a BeforeModelCallback that frames every top-level
// FunctionResponse entry as untrusted data for prompt-injection defense
// (depth-1 framing, D1):
//
//   - non-empty strings frame once with the annotate-only wrapper (D3: tags
//     neutralized, content kept, never [BLOCKED]); no length exemption - short
//     payloads frame too. The empty string stays unwrapped because it carries
//     no content.
//   - maps, slices, structs, pointers, and any other non-scalar value
//     serialize deterministically (encoding/json, sorted map keys), neutralize
//     framing tags in the serialized form, and frame once. The guard never
//     descends into the serialized payload; fail closed by default so no
//     unrecognized value passes through unframed.
//   - numbers, bools, and nil-like values (nil, typed-nil maps/slices/pointers
//     that encode to null) stay untouched (they cannot carry instructions).
//
// Idempotency: a top-level string that already carries our exact frame is
// byte-stable (the wrapper owns the own-frame rule); a container becomes a
// framed string on the first pass, so a second pass handles it as a string
// leaf. FunctionCall parts are untouched. The callback returns (nil, nil) to
// let the LLM call proceed unchanged.
func ToolResultGuard(ctx agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
	if req == nil {
		return nil, nil
	}
	for _, content := range req.Contents {
		if content == nil {
			continue
		}
		for _, part := range content.Parts {
			if part == nil || part.FunctionResponse == nil {
				continue
			}
			fr := part.FunctionResponse
			if fr.Response == nil {
				continue
			}
			frameTopLevelResponse(fr.Response)
		}
	}
	return nil, nil
}

// frameTopLevelResponse frames each top-level entry of a FunctionResponse
// map according to D1. It never recurses into maps or slices: any non-scalar
// value is serialized as one JSON string and framed once (fail closed).
func frameTopLevelResponse(resp map[string]any) {
	for k, v := range resp {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if s != "" {
				resp[k] = hctx.WrapUntrustedDataAnnotateOnly(s)
			}
			continue
		}
		if isPassthroughScalar(v) {
			continue
		}
		resp[k] = frameSerializedValue(v)
	}
}

// isPassthroughScalar reports whether v cannot carry instructions and must
// stay untouched: numbers, bools, and nil-like values (nil, typed-nil
// containers/pointers that JSON-encode to null). Every other value, including
// structs, time.Time, non-nil pointers, and unknown kinds, is framed fail
// closed by the caller.
func isPassthroughScalar(v any) bool {
	if v == nil {
		return true
	}
	if _, ok := v.(json.Number); ok {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

// frameSerializedValue serializes a container deterministically (encoding/json
// emits map keys sorted), neutralizes any framing tags through the
// annotate-only wrapper, and frames the serialized form once. On a marshal
// failure it fails closed by framing a readable representation instead of
// leaving the payload unframed.
func frameSerializedValue(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return hctx.WrapUntrustedDataAnnotateOnly(fmt.Sprint(v))
	}
	return hctx.WrapUntrustedDataAnnotateOnly(string(data))
}
