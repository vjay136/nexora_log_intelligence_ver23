package controlplane

import (
	"bytes"
	"net/http"
	"testing"
)

func TestAuditArchiveStatusInSystemSyncAndMetrics(t *testing.T) {
	f := newAPIFixture(t)
	for _, route := range []string{"/api/v1/system", "/api/v1/sync/snapshot"} {
		resp, data := f.request(http.MethodGet, route, nil)
		if resp.StatusCode != 200 {
			t.Fatal(route, resp.StatusCode)
		}
		fields := decodeMap(t, data)
		if route == "/api/v1/sync/snapshot" {
			fields = fields["storage"].(map[string]any)
		}
		archive, ok := fields["audit_archive"].(map[string]any)
		if !ok || archive["verified_at"] == nil || archive["disk_status"] == nil || archive["segment_bytes"] != float64(8<<20) {
			t.Fatalf("%s missing archive fields: %v", route, archive)
		}
	}
	res, metrics := f.request(http.MethodGet, "/api/v1/metrics/openmetrics", nil)
	if res.StatusCode != 200 || !bytes.Contains(metrics, []byte("\nnli_controller_audit_chain_verified 1\n")) || !bytes.Contains(metrics, []byte("\nnli_controller_audit_archive_errors 0\n")) {
		t.Fatal("archive meters unavailable", res.StatusCode)
	}
}
