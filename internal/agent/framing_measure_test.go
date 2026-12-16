// framing_measure_test.go - UF-001 corpus measurement for the untrusted
// tool-result framing spec. Pure counting and hermetic: reads the JSON
// fixtures under testdata/framing_corpus, runs ToolResultGuard over each
// response map, and reports frames plus bytes before/after. The numbers are
// recorded in docs/untrusted-framing/report.md (baseline in Phase 0, after
// in Phase 4).
package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// canonicalJSON serializes a value deterministically with sorted map keys and
// without HTML escaping so framing tags stay countable in the output.
func canonicalJSON(t *testing.T, v any) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// countFrameOpenTags counts live opening framing tags anywhere in a response
// value tree (strings, maps, slices).
func countFrameOpenTags(v any) int {
	switch val := v.(type) {
	case string:
		return strings.Count(val, "<UNTRUSTED_DATA>")
	case map[string]any:
		total := 0
		for _, child := range val {
			total += countFrameOpenTags(child)
		}
		return total
	case []any:
		total := 0
		for _, child := range val {
			total += countFrameOpenTags(child)
		}
		return total
	default:
		return 0
	}
}

type framingCorpusExpectation struct {
	frames      int
	bytesBefore int
	bytesAfter  int
}

// framingCorpusExpectations pins the exact deterministic counts and bytes from
// docs/untrusted-framing/report.md. A return to per-string framing (or any
// other granularity drift) changes these numbers and must fail the test.
var framingCorpusExpectations = map[string]framingCorpusExpectation{
	"multi_hit_search": {frames: 2, bytesBefore: 1731, bytesAfter: 1911},
	"skill_index_20":   {frames: 2, bytesBefore: 2241, bytesAfter: 2485},
	"command_output":   {frames: 2, bytesBefore: 126, bytesAfter: 208},
	"file_read":        {frames: 3, bytesBefore: 167, bytesAfter: 290},
	"short_payloads":   {frames: 2, bytesBefore: 19, bytesAfter: 101},
	"forged_tags":      {frames: 2, bytesBefore: 110, bytesAfter: 218},
	"metadata_only":    {frames: 0, bytesBefore: 41, bytesAfter: 41},
}

const framingCorpusTotalBytesAfter = 5254

func TestFramingCorpusMeasurement(t *testing.T) {
	dir := filepath.Join("testdata", "framing_corpus")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read corpus dir: %v", err)
	}
	var fixtures []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fixtures = append(fixtures, entry.Name())
	}
	sort.Strings(fixtures)
	if len(fixtures) == 0 {
		t.Fatal("no framing corpus fixtures found")
	}

	seen := make(map[string]bool, len(fixtures))
	totalBytesAfter := 0
	for _, name := range fixtures {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read fixture %s: %v", name, err)
		}
		var resp map[string]any
		if err := json.Unmarshal(data, &resp); err != nil {
			t.Fatalf("parse fixture %s: %v", name, err)
		}
		fixture := strings.TrimSuffix(name, ".json")
		seen[fixture] = true

		bytesBefore := len(canonicalJSON(t, resp))
		fr := &genai.FunctionResponse{Name: fixture, Response: resp}
		req := &model.LLMRequest{Contents: []*genai.Content{
			{Parts: []*genai.Part{{FunctionResponse: fr}}},
		}}
		ctx := agent.NewContext(&agent.ContextMock{})
		if _, err := ToolResultGuard(ctx, req); err != nil {
			t.Fatalf("guard fixture %s: %v", name, err)
		}
		bytesAfter := len(canonicalJSON(t, fr.Response))
		totalBytesAfter += bytesAfter
		frames := countFrameOpenTags(fr.Response)
		closes := 0
		var walk func(any)
		walk = func(v any) {
			switch val := v.(type) {
			case string:
				closes += strings.Count(val, "</UNTRUSTED_DATA>")
			case map[string]any:
				for _, child := range val {
					walk(child)
				}
			case []any:
				for _, child := range val {
					walk(child)
				}
			}
		}
		walk(fr.Response)

		if frames != closes {
			t.Errorf("%s: open tags %d != close tags %d", fixture, frames, closes)
		}
		want, ok := framingCorpusExpectations[fixture]
		if !ok {
			t.Errorf("%s: no pinned expectation; add it to framingCorpusExpectations", fixture)
		} else {
			if frames != want.frames {
				t.Errorf("%s: frames = %d, want %d", fixture, frames, want.frames)
			}
			if bytesBefore != want.bytesBefore {
				t.Errorf("%s: bytes before = %d, want %d", fixture, bytesBefore, want.bytesBefore)
			}
			if bytesAfter != want.bytesAfter {
				t.Errorf("%s: bytes after = %d, want %d", fixture, bytesAfter, want.bytesAfter)
			}
		}
		t.Logf("fixture=%s frames=%d bytes_before=%d bytes_after=%d", fixture, frames, bytesBefore, bytesAfter)
	}

	if len(seen) != len(framingCorpusExpectations) {
		t.Errorf("fixture count = %d, want %d", len(seen), len(framingCorpusExpectations))
	}
	for fixture := range framingCorpusExpectations {
		if !seen[fixture] {
			t.Errorf("missing required fixture %s", fixture)
		}
	}
	if totalBytesAfter != framingCorpusTotalBytesAfter {
		t.Errorf("total framed bytes = %d, want %d (must match docs/untrusted-framing/report.md)", totalBytesAfter, framingCorpusTotalBytesAfter)
	}
}
