package util

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestStringSliceUnmarshal pins the coercion contract: arrays pass
// through, provider-serialized strings decode, and degenerate forms
// degrade to nil or a single choice instead of failing the tool call.
func TestStringSliceUnmarshal(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  StringSlice
		isNil bool
	}{
		{"array", `["a","b"]`, StringSlice{"a", "b"}, false},
		{"empty array", `[]`, StringSlice{}, false},
		{"null", `null`, nil, true},
		// The reported clarify failure: model serialized choices.
		{"stringified array", `"[\"ODE (ordinary) — init\", \"PDE (partial)\"]"`,
			StringSlice{"ODE (ordinary) — init", "PDE (partial)"}, false},
		{"stringified empty array", `"[]"`, StringSlice{}, false},
		{"plain string", `"just one"`, StringSlice{"just one"}, false},
		{"blank string", `"  "`, nil, true},
		// No comma-splitting: choices legitimately contain commas.
		{"commas kept", `"a, b, c"`, StringSlice{"a, b, c"}, false},
		{"bracket prefix kept verbatim", `"[not json"`, StringSlice{"[not json"}, false},
		// Invalid inner content stays verbatim, including trailing garbage.
		{"stringified array trailing garbage kept verbatim", `"[\"a\"]garbage"`, StringSlice{`["a"]garbage`}, false},
		{"numbers", `[1, 2.5, true]`, StringSlice{"1", "2.5", "true"}, false},
		{"nulls skipped", `["a", null, "b"]`, StringSlice{"a", "b"}, false},
		{"top number", `5`, StringSlice{"5"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got StringSlice
			if err := json.Unmarshal([]byte(c.raw), &got); err != nil {
				t.Fatalf("Unmarshal(%q): %v", c.raw, err)
			}
			if c.isNil {
				if got != nil {
					t.Fatalf("Unmarshal(%q) = %q, want nil", c.raw, got)
				}
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Unmarshal(%q) = %q, want %q", c.raw, got, c.want)
			}
		})
	}
}

// TestStringSliceInvalidArrayErrors documents the boundary: a raw
// (non-string) malformed array is still an error - only the string
// form degrades gracefully.
func TestStringSliceInvalidArrayErrors(t *testing.T) {
	var got StringSlice
	if err := json.Unmarshal([]byte(`["a",`), &got); err == nil {
		t.Fatal("malformed array: want error, got nil")
	}
}

// TestStrictStringSliceUnmarshal pins the data-bearing variant's accepted
// forms: it matches StringSlice on real arrays, stringified arrays, bare
// strings, blanks, and nulls.
func TestStrictStringSliceUnmarshal(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  StrictStringSlice
		isNil bool
	}{
		{"array", `["a","b"]`, StrictStringSlice{"a", "b"}, false},
		{"empty array", `[]`, StrictStringSlice{}, false},
		{"null", `null`, nil, true},
		{"stringified array", `"[\"a\", \"b\"]"`, StrictStringSlice{"a", "b"}, false},
		{"stringified empty array", `"[]"`, StrictStringSlice{}, false},
		{"plain string", `"just one"`, StrictStringSlice{"just one"}, false},
		{"blank string", `"  "`, nil, true},
		{"commas kept", `"a, b, c"`, StrictStringSlice{"a, b, c"}, false},
		{"numbers", `[1, 2.5, true]`, StrictStringSlice{"1", "2.5", "true"}, false},
		{"nulls skipped", `["a", null, "b"]`, StrictStringSlice{"a", "b"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got StrictStringSlice
			if err := json.Unmarshal([]byte(c.raw), &got); err != nil {
				t.Fatalf("Unmarshal(%q): %v", c.raw, err)
			}
			if c.isNil {
				if got != nil {
					t.Fatalf("Unmarshal(%q) = %q, want nil", c.raw, got)
				}
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Unmarshal(%q) = %q, want %q", c.raw, got, c.want)
			}
		})
	}
}

// TestStrictStringSliceRejectsBracketGarbage pins the strict fallback: a
// string that starts with '[' but is not valid JSON must error, not persist
// as a single garbage element (unlike StringSlice's clarify behavior).
func TestStrictStringSliceRejectsBracketGarbage(t *testing.T) {
	for _, raw := range []string{
		`"[fcsm, testing, completion]"`,
		`"[not json"`,
		`"[\"a\",]"`,
		`"[\"a\"]garbage"`,
		`"[\"a\"] [\"b\"]"`,
	} {
		t.Run(raw, func(t *testing.T) {
			var got StrictStringSlice
			err := json.Unmarshal([]byte(raw), &got)
			if err == nil {
				t.Fatalf("Unmarshal(%q) = %q, want error", raw, got)
			}
			if !strings.Contains(err.Error(), "JSON array of strings") {
				t.Fatalf("error %q is not actionable", err)
			}
		})
	}
}
