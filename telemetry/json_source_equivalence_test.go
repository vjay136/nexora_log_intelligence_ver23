package telemetry

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func FuzzOrderedStringEncoding(f *testing.F) {
	for _, value := range []string{"", "text", "<script>&", "\u2028", "\x7f", "\xff", "\n\\\""} {
		f.Add(value, "field")
	}
	f.Fuzz(func(t *testing.T, value, key string) {
		fields := map[string]any{key: value}
		got, err := (OrderedFields{Fields: fields, Order: []string{key, key}}).MarshalJSON()
		want, refErr := json.Marshal(fields)
		if err != nil || refErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("ordered encoding differs from encoding/json for %q: %q != %q", key, got, want)
		}
	})
}

func FuzzJSONSourceEquivalence(f *testing.F) {
	for _, input := range []string{`{"a":"b","a":"last"}`, `{"":"","x":"y"}`, `{"nested":{"x":42}}`, `{"x":"é"}`, `{"x":"\""}`, `{"x":"ok"}{"y":"z"}`, "{\"a\":\"\xff\"}"} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		got, spans, err := DecodeJSONObject(input)
		want, offsets, refErr := decodeStandardObject(input)
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(spans, offsets) || !reflect.DeepEqual(err, refErr) {
			t.Fatalf("decoders disagree for %q", input)
		}
	})
}

func BenchmarkJSONSourceDecode(b *testing.B) {
	const fields = `{"timestamp":"2026-12-01T12:00:00Z","service":"smtp","host":"node","message":"`
	input := fields + strings.Repeat("x", 512-len(fields)-2) + `"}`
	for _, tc := range []struct {
		name   string
		decode func(string) (map[string]any, map[string]SourceSpan, error)
	}{{"standard", decodeStandardObject}, {"candidate", DecodeJSONObject}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				values, spans, err := tc.decode(input)
				if err != nil || len(values) != 4 || len(spans) != 4 {
					b.Fatal("invalid decoded benchmark record", err)
				}
			}
		})
	}
}
