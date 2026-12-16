// stringslice.go - tolerant string-slice tool input.
//
// Some providers/models serialize a []string tool argument as a single
// JSON-encoded string instead of an array (e.g. clarify's choices
// arriving as "[\"a\", \"b\"]"). ADK validates raw args against the
// inferred schema before the handler runs, so the call fails with a
// schema error like:
//
//	validating /properties/choices: type: ["a", ...] has type "string",
//	want one of "null, array"
//
// StringSlice accepts both forms: a JSON array, or a string holding a
// JSON array, an empty string (nil), or one bare choice. NewDocTool
// widens the inferred schema of StringSlice fields to include "string"
// so validation passes and this coercion runs.
//
// StrictStringSlice is the data-bearing variant: same accepted forms, but a
// string that starts with '[' and is not a valid JSON array is rejected with
// an actionable error instead of being kept verbatim. Clarify's choice list
// keeps StringSlice's verbatim fallback; tags/dependencies/filters must never
// persist bracket-garbage.
package util

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// StringSlice is a []string tool-input field that also accepts a JSON
// string: a stringified array decodes element-wise, an empty string
// decodes to nil, and any other string decodes to a single choice.
// Deliberately never comma-splits: legitimate choices contain commas.
type StringSlice []string

// StrictStringSlice is a []string tool-input field with the same tolerant
// decoding as StringSlice (array, stringified array, or bare string), except
// that a string starting with '[' that is not valid JSON is an error instead
// of being kept verbatim as one element.
type StrictStringSlice []string

// UnmarshalJSON implements json.Unmarshaler.
func (s *StringSlice) UnmarshalJSON(data []byte) error {
	vals, err := decodeStringSlice(data, false)
	if err != nil {
		return err
	}
	*s = StringSlice(vals)
	return nil
}

// UnmarshalJSON implements json.Unmarshaler.
func (s *StrictStringSlice) UnmarshalJSON(data []byte) error {
	vals, err := decodeStringSlice(data, true)
	if err != nil {
		return err
	}
	*s = StrictStringSlice(vals)
	return nil
}

// decodeStringSlice decodes the shared tolerant forms. When strictBracket is
// true, a string starting with '[' that is not valid JSON is rejected.
func decodeStringSlice(data []byte, strictBracket bool) (StringSlice, error) {
	t := bytes.TrimSpace(data)
	if len(t) == 0 || string(t) == "null" {
		return nil, nil
	}
	switch t[0] {
	case '[':
		raw, err := decodeJSONArray(t)
		if err != nil {
			return nil, err
		}
		return stringifyElements(raw), nil
	case '"':
		var str string
		if err := json.Unmarshal(t, &str); err != nil {
			return nil, err
		}
		if strings.TrimSpace(str) == "" {
			return nil, nil
		}
		// Provider-serialized array: decode element-wise. When the
		// string merely starts with '[' but is not valid JSON, StringSlice
		// keeps it verbatim as one choice; StrictStringSlice rejects it.
		if inner := bytes.TrimSpace([]byte(str)); len(inner) > 0 && inner[0] == '[' {
			if raw, err := decodeJSONArray(inner); err == nil {
				return stringifyElements(raw), nil
			} else if strictBracket {
				return nil, fmt.Errorf(
					"invalid stringified array %q: starts with '[' but is not valid JSON; send a JSON array of strings like [\"a\",\"b\"]",
					str,
				)
			}
		}
		return StringSlice{str}, nil
	default:
		var v any
		if err := json.Unmarshal(t, &v); err != nil {
			return nil, err
		}
		if v == nil {
			return nil, nil
		}
		return StringSlice{jsonScalarToString(v)}, nil
	}
}

// decodeJSONArray decodes a JSON array preserving number literals and
// rejects any trailing content after the array.
func decodeJSONArray(data []byte) ([]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw []any
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("stringslice: invalid array: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("stringslice: invalid array: unexpected trailing JSON value")
		}
		return nil, fmt.Errorf("stringslice: invalid array: trailing data: %w", err)
	}
	return raw, nil
}

// stringifyElements converts decoded array elements to strings,
// skipping nulls (a null choice carries no information). An explicit JSON
// array always yields a non-nil slice so callers can distinguish [] from an
// omitted or null field.
func stringifyElements(raw []any) StringSlice {
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if v == nil {
			continue
		}
		out = append(out, jsonScalarToString(v))
	}
	return out
}

// jsonScalarToString renders one decoded JSON value as a choice string.
func jsonScalarToString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	default:
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
		return fmt.Sprintf("%v", v)
	}
}
