package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

var ErrTrailingJSON = errors.New("trailing JSON content")

// DecodeJSONObject preserves standard JSON decoding and records the exact value
// offsets of top-level source fields. Repeated keys retain the last occurrence.
func DecodeJSONObject(input string) (map[string]any, map[string]SourceSpan, error) {
	if values, spans := compactStringFields(input); values != nil {
		return values, spans, nil
	}
	return decodeStandardObject(input)
}

// Handle compact JSON objects containing plain ASCII strings in one pass.
// The standard decoder owns escaping, Unicode, nested values and diagnostics.
func compactStringFields(input string) (map[string]any, map[string]SourceSpan) {
	if !strings.HasPrefix(input, "{\"") || !strings.HasSuffix(input, "\"}") {
		return nil, nil
	}
	values := make(map[string]any)
	spans := make(map[string]SourceSpan)
	for pos := 1; pos < len(input); {
		keyStart := pos + 1
		keyEnd := plainStringEnd(input, keyStart)
		if keyEnd < 0 || !strings.HasPrefix(input[keyEnd+1:], ":\"") {
			break
		}
		start := keyEnd + 2
		end := plainStringEnd(input, start+1)
		if end < 0 {
			break
		}
		key := input[keyStart:keyEnd]
		values[key] = input[start+1 : end]
		spans[key] = SourceSpan{Start: start, End: end + 1}
		if end+2 == len(input) && input[end+1] == '}' {
			return values, spans
		}
		if !strings.HasPrefix(input[end+1:], ",\"") {
			break
		}
		pos = end + 2
	}
	return nil, nil
}

func plainStringEnd(input string, start int) int {
	for i := start; i < len(input); i++ {
		c := input[i]
		if c == '"' {
			return i
		}
		if c < 0x20 || c >= 0x80 || c == '\\' {
			break
		}
	}
	return -1
}

func decodeStandardObject(input string) (map[string]any, map[string]SourceSpan, error) {
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.UseNumber()
	first, err := decoder.Token()
	if err != nil {
		return nil, nil, err
	}
	if first != json.Delim('{') {
		return nil, nil, fmt.Errorf("JSON log must be an object")
	}
	values := map[string]any{}
	spans := map[string]SourceSpan{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, nil, fmt.Errorf("JSON object key must be a string")
		}
		start := int(decoder.InputOffset())
		for start < len(input) && strings.ContainsRune(" :\t\r\n", rune(input[start])) {
			start++
		}
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, nil, err
		}
		values[name] = value
		spans[name] = SourceSpan{Start: start, End: int(decoder.InputOffset())}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, nil, ErrTrailingJSON
	}
	return values, spans, nil
}
