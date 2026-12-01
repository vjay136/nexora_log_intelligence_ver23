package engine

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func BenchmarkFormatFingerprintJSON(b *testing.B) {
	prefix := `{"timestamp":"2026-10-14T00:00:00Z","service":"bench","hostname":"nli-throughput","level":"INFO","message":"`
	line := prefix + strings.Repeat("x", 509-len(prefix)) + `"}`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		FormatFingerprint(line, "json")
	}
}

func TestCompactFingerprintPreservesProfileAndDigest(t *testing.T) {
	for _, tc := range []struct {
		line    string
		profile []string
	}{
		{`{"timestamp":"2026-10-14T00:00:00Z","message":"hello"}`, []string{"format:json", "has_colon", "has_quoted_fields"}},
		{`{"message":"user=alice detail=bob token:1 foo|bar"}`, []string{"format:json", "has_equals", "has_colon", "has_pipe_delimiter", "has_quoted_fields", "key_value_fields", "field:detail", "field:token"}},
	} {
		digest := sha256.Sum256([]byte("json\x00" + strings.Join(tc.profile, "\x00") + "\x00" + fingerprintShape(tc.line)))
		got, profile := FormatFingerprint(tc.line, "json")
		if !reflect.DeepEqual(profile, tc.profile) || got != fmt.Sprintf("%x", digest[:12]) {
			t.Fatalf("fingerprint %s / %v; want %x / %v", got, profile, digest[:12], tc.profile)
		}
	}
}
func FuzzCompactStringJSONShape(f *testing.F) {
	for _, input := range []string{
		`{"timestamp":"2026-10-14T00:00:00Z","msg":"10.0.0.1 user=vee"}`,
		`[{"id":"fe1f05e4-d708-41cb-9a7d-b767785ac14a"},{"n":"one's host:1"}]`,
		`{"extra":"quoted \"value\""}`, `{"number":1.25}`, ` { "a": "b" }`, `{"truncated":"abc`,
		`{"k":"Kelvin 'quoted' 😀|value"}`, `{"msg":" value=1 user:a"}`, `{"":""}`,
	} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > fingerprintInputLimit {
			input = input[:fingerprintInputLimit]
		}
		if got, ok := compactStringJSONShape(input); ok {
			if want := fingerprintShape(input); got != want {
				t.Fatalf("shape %q, want %q for %q", got, want, input)
			}
		}
	})
}
