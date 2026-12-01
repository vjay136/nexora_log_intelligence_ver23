package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"nexora.local/nli-v20/internal/fleet"
	"nexora.local/nli-v20/internal/protocol"
	metastore "nexora.local/nli-v20/internal/store"
	"nexora.local/nli-v20/telemetry"
)

// Set NLI_CONTROLLER_LOAD_TEST=1 to exercise synthetic reconnect bursts.
// No production credentials, nodes or network interfaces are needed.
func TestControllerReconnectBurst(t *testing.T) {
	if os.Getenv("NLI_CONTROLLER_LOAD_TEST") != "1" {
		t.Skip("opt-in load test")
	}
	const count, workers = 1200, 48
	sourceCount, capacity := 2, 0
	if os.Getenv("NLI_CONTROLLER_TEN_SOURCES") == "1" {
		sourceCount, capacity = 10, 12000
	}
	paced := os.Getenv("NLI_CONTROLLER_PACED_TEST") == "1"
	publication := 10 * time.Second
	rounds := 2
	if paced && os.Getenv("NLI_CONTROLLER_PACED_EXTENDED") == "1" {
		rounds = 6
	}
	if paced && os.Getenv("NLI_CONTROLLER_PACED_SLOW") == "1" {
		publication = 30 * time.Second
		rounds = 3
		if os.Getenv("NLI_CONTROLLER_PACED_SOAK") == "1" {
			rounds = 10
			if os.Getenv("NLI_CONTROLLER_PACED_LONG") == "1" {
				rounds = 20
			}
		}
	}
	dir := t.TempDir()
	nodes := make([]fleet.Node, count)
	token := func(i int) string { return fmt.Sprintf("controller-load-test-only-%04d", i) }
	for i := range nodes {
		hash := sha256.Sum256([]byte(token(i)))
		id := fmt.Sprintf("load-%04d", i)
		nodes[i] = fleet.Node{ID: id, Hostname: id, TokenHash: hex.EncodeToString(hash[:])}
	}
	data, err := json.Marshal(nodes)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fleet.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	segmentBytes := int64(0)
	if os.Getenv("NLI_CONTROLLER_PACED_LONG") == "1" {
		segmentBytes = 1 << 20
	}
	s, err := New(Config{AuditSegmentBytes: segmentBytes, StreamSourceCapacity: capacity, StateDir: dir, WebDir: t.TempDir(), EnrollmentToken: "test-enroll-token-1234567890", BootstrapAdminPassword: "Local-load-test-only123!", AuditKey: bytes.Repeat([]byte{1}, 32), CSRFKey: bytes.Repeat([]byte{2}, 32), AssuranceKey: bytes.Repeat([]byte{3}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	host := httptest.NewTLSServer(s.Mux())
	defer host.Close()
	client := host.Client()
	client.Timeout = 60 * time.Second
	sub, _, ok := s.streamTelemetry.Subscribe()
	if !ok {
		t.Fatal("subscriber unavailable")
	}
	defer s.streamTelemetry.Unsubscribe(sub)
	inventory := &protocol.InputRuntimeInventory{ConfigPath: "/etc/nli/client.json"}
	for i := 0; i < sourceCount; i++ {
		inventory.Inputs = append(inventory.Inputs, protocol.InputRuntimeFile{Path: fmt.Sprintf("/%02d.log", i), Service: "fixture", State: "present"})
	}
	var cadenceStart time.Time
	for phase := 0; phase <= rounds; phase++ {
		jobs := make(chan int, count)
		for i := range nodes {
			jobs <- i
		}
		close(jobs)
		elapsed := make([]time.Duration, count)
		schedule, heartbeatTimes, pollTimes := make([]time.Duration, count), make([]time.Duration, count), make([]time.Duration, count)
		errs := make(chan error, count)
		start := time.Now()
		if phase == 1 {
			cadenceStart = start
		}
		var wg sync.WaitGroup
		for j := 0; j < workers; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range jobs {
					node := nodes[i].ID
					endpoint := "/api/v1/node/heartbeat"
					heartbeat := protocol.HeartbeatRequest{NodeID: node, Version: "load-fixture", InputInventory: inventory, Metrics: protocol.Metrics{Received: 222, Parsed: 222}}
					var payload any = heartbeat
					if phase > 0 {
						if paced {
							due := cadenceStart.Add(time.Duration(phase-1)*publication + time.Duration(i)*publication/count)
							time.Sleep(time.Until(due))
							schedule[i] = time.Since(due)
						}
						endpoint = "/api/v1/node/stream-telemetry"
						files := make([]telemetry.StreamFileTelemetry, sourceCount)
						for k := range files {
							files[k] = source(fmt.Sprintf("/%02d.log", k), uint64(phase), uint64(phase), 0)
						}
						batch := syncBatch(node, "load-generation", uint64(phase), files...)
						if paced {
							batch.PublicationIntervalMS, batch.CollectionIntervalMS = publication.Milliseconds(), publication.Milliseconds()
						}
						payload = batch
					}
					body, err := json.Marshal(payload)
					if err != nil {
						errs <- err
						continue
					}
					req, err := http.NewRequest(http.MethodPost, host.URL+endpoint, bytes.NewReader(body))
					if err != nil {
						errs <- err
						continue
					}
					req.Header.Set("Authorization", "Bearer "+token(i))
					req.Header.Set("X-NLI-Node-ID", node)
					req.Header.Set("Content-Type", "application/json")
					began := time.Now()
					res, err := client.Do(req)
					if err != nil {
						errs <- err
						continue
					}
					reply, err := io.ReadAll(res.Body)
					res.Body.Close()
					elapsed[i] = time.Since(began)
					if err != nil || res.StatusCode != 200 {
						errs <- fmt.Errorf("read=%v status=%d: %.120s", err, res.StatusCode, reply)
						continue
					}
					if phase > 0 {
						var status telemetry.SyncIngestResult
						if json.Unmarshal(reply, &status) != nil || status.Status != "accepted" {
							errs <- fmt.Errorf("bad ingest acknowledgement: %.120s", reply)
							continue
						}
					}
					controlStride := int(30 * time.Second / publication)
					if paced && phase > 0 && i%controlStride == (phase-1)%controlStride {
						hb, _ := json.Marshal(heartbeat)
						for _, extra := range []struct {
							method, path string
							body         []byte
							code         int
						}{
							{http.MethodPost, "/api/v1/node/heartbeat", hb, 200},
							{http.MethodGet, "/api/v1/node/commands/next?node_id=" + node, nil, 204},
						} {
							req, err := http.NewRequest(extra.method, host.URL+extra.path, bytes.NewReader(extra.body))
							if err != nil {
								errs <- err
								break
							}
							req.Header.Set("Authorization", "Bearer "+token(i))
							req.Header.Set("X-NLI-Node-ID", node)
							req.Header.Set("Content-Type", "application/json")
							extraStart := time.Now()
							resp, err := client.Do(req)
							if err != nil {
								errs <- err
								break
							}
							_, err = io.Copy(io.Discard, resp.Body)
							resp.Body.Close()
							if extra.method == http.MethodPost {
								heartbeatTimes[i] = time.Since(extraStart)
							} else {
								pollTimes[i] = time.Since(extraStart)
							}
							if err != nil || resp.StatusCode != extra.code {
								errs <- fmt.Errorf("%s %d, read %v", extra.path, resp.StatusCode, err)
								break
							}
						}
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		seconds := time.Since(start).Seconds()
		sort.Slice(elapsed, func(i, j int) bool { return elapsed[i] < elapsed[j] })
		t.Logf("phase=%d requests=%d workers=%d seconds=%.3f requests/s=%.1f p95=%v p99=%v", phase, count, workers, seconds, float64(count)/seconds, elapsed[(95*count-1)/100], elapsed[(99*count-1)/100])
		if paced && phase > 0 {
			for name, times := range map[string][]time.Duration{"schedule": schedule, "heartbeat_http": heartbeatTimes, "poll_http": pollTimes} {
				sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
				first := sort.Search(len(times), func(i int) bool { return times[i] > 0 })
				if first < len(times) {
					observed := times[first:]
					t.Logf("%s p99=%s max=%s", name, observed[(99*len(observed)-1)/100], observed[len(observed)-1])
				}
			}
			t.Logf("offered cadence=%v cumulative_drain_past_window=%v", publication, time.Since(cadenceStart)-time.Duration(phase)*publication)
		}
	}
	browser := *client
	browser.Jar, _ = cookiejar.New(nil)
	f := apiFixture{t: t, client: &browser, http: host, server: s}
	f.login("admin", "Local-load-test-only123!")
	began := time.Now()
	response, err := browser.Get(host.URL + "/api/v1/sync/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("snapshot API", response.Status)
	}
	var snap telemetry.SyncSnapshot
	decoder := json.NewDecoder(response.Body)
	if err := decoder.Decode(&snap); err != nil {
		t.Fatal(err)
	}
	t.Logf("authenticated Webapp snapshot sources=%d bytes=%d elapsed=%s", len(snap.Sources), decoder.InputOffset(), time.Since(began))
	if len(snap.Sources) != sourceCount*count || snap.Aggregate.NormalizedRecordsTotal != uint64(sourceCount*rounds*count) || snap.Diagnostics.RejectedBatches != 0 {
		t.Fatal("final source reconciliation failed")
	}
	for index, sample := range snap.Sources {
		if sample.NodeID != nodes[index/sourceCount].ID || sample.Source != fmt.Sprintf("/%02d.log", index%sourceCount) {
			t.Fatal("unexpected snapshot identity", index, sample.NodeID, sample.Source)
		}
		if sample.Normalized != uint64(rounds) || sample.Sequence != uint64(rounds) || (paced && sample.Freshness != telemetry.FreshnessLive) {
			t.Fatal("incomplete source", sample.NodeID)
		}
	}
	documents, err := filepath.Glob(filepath.Join(dir, "metadata", "fleet-sync", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(documents) != count {
		t.Fatalf("expected one semantic fleet-sync revision per unchanged node, got %d; state directory %s", len(documents), dir)
	}
	if segmentBytes > 0 {
		started := time.Now()
		if err := s.audit.Verify(); err != nil {
			t.Fatal(err)
		}
		audit := s.audit.Status()
		if audit.ArchivedSegments == 0 || audit.ArchiveError != "" || audit.VerificationError != "" {
			t.Fatalf("archive failure %+v", audit)
		}
		t.Logf("verified audit archives segments=%d compressed_bytes=%d active_bytes=%d verification=%s", audit.ArchivedSegments, audit.ArchivedBytes, audit.ActiveBytes, time.Since(started))
	}
	persisted := fleet.New(path)
	for _, n := range nodes {
		got, ok := persisted.Get(n.ID)
		if !ok || got.Metrics == nil || got.Metrics.Parsed != 222 {
			t.Fatal("heartbeat not persisted", n.ID)
		}
	}
}

func TestSlowSourceFreshnessTracksPublicationInterval(t *testing.T) {
	h := NewStreamHub(1)
	b := syncBatch("slow", "generation", 1, source("log", 1, 1, 0))
	b.PublicationIntervalMS = 10000
	h.PublishBatch(b)
	now := h.Snapshot()[0].ControllerReceivedAt
	for _, tc := range []struct {
		delay  time.Duration
		status string
	}{{12 * time.Second, telemetry.FreshnessLive}, {21 * time.Second, telemetry.FreshnessDelayed}, {51 * time.Second, telemetry.FreshnessStale}, {151 * time.Second, telemetry.FreshnessDisconnected}} {
		h.mu.Lock()
		got := h.snapshotLocked(now.Add(tc.delay))[0].Freshness
		h.mu.Unlock()
		if got != tc.status {
			t.Errorf("after %v: %v, want %v", tc.delay, got, tc.status)
		}
	}
}

func TestFleetSourceCapacityRejectsWholeBatchAndAllowsRetry(t *testing.T) {
	f := newAPIFixture(t)
	h := f.server.streamTelemetry
	files := make([]telemetry.StreamFileTelemetry, 10)
	for i := range files {
		files[i] = source(fmt.Sprintf("/%02d.log", i), 1, 1, 0)
	}
	// Seed the first 9,999 rows directly so the boundary check stays fast
	// enough for the regression suite. One slot remains for a ten-file batch.
	for n := 0; n < 1000; n++ {
		for i, file := range files {
			if n == 999 && i == 9 {
				break
			}
			file.NodeID = fmt.Sprintf("load-%04d", n)
			if !h.storeLocked(file) {
				t.Fatal("seed failed")
			}
		}
	}
	rev := h.revision.Load()
	for n := 1000; n < 1200; n++ {
		id := fmt.Sprintf("load-%04d", n)
		result := h.PublishBatch(syncBatch(id, "load-generation", 1, files...))
		if result.Status != "source_capacity" || result.Revision != rev || len(h.latest) != 9999 {
			t.Fatal("over-capacity batch partially accepted", n, result)
		}
	}
	const id = "load-1000"
	const token = "capacity-fixture-token"
	f.server.fleet.Register(&fleet.Node{ID: id, Hostname: id})
	if err := f.server.fleet.SetToken(id, token); err != nil {
		t.Fatal(err)
	}
	batch := syncBatch(id, "load-generation", 1, files...)
	body, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	post := func() (*http.Response, []byte) {
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/v1/node/stream-telemetry", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res, data
	}
	res, _ := post()
	if res.StatusCode != 503 || res.Header.Get("X-NLI-Diagnostic-Code") != "source_capacity" || res.Header.Get("Retry-After") == "" {
		t.Fatal("missing capacity rejection", res.Status)
	}
	h.PublishBatch(syncBatch("load-0999", "load-generation", 1))
	res, data := post()
	var result telemetry.SyncIngestResult
	if res.StatusCode != 200 || json.Unmarshal(data, &result) != nil || result.Status != "accepted" || len(h.latest) != 10000 {
		t.Fatal("same sequence did not recover", res.Status, result)
	}
}

func TestHeartbeatBundleInvalidatedOnPublishedKeyChange(t *testing.T) {
	f := newAPIFixture(t)
	ctx := context.Background()
	s := f.server
	s.fleetSyncMu.Lock()
	defer s.fleetSyncMu.Unlock()
	current := func() string {
		t.Helper()
		bundle, err := s.heartbeatParserBundle(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.bundleRecovery.heartbeatExpires = time.Now().Add(time.Hour)
		return bundle.BundleHash
	}
	before := current()
	doc := metastore.Document{Collection: "known-keys", ID: "cache-test", State: "active", CreatedBy: "fixture", Payload: []byte(`{"name":"heartbeat test","config":{"keys":["cache_test"]},"review_state":"active"}`)}
	if _, err := s.metadata.Put(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if current() == before {
		t.Fatal("published asset remained hidden behind cached bundle")
	}
	if err := s.metadata.Delete(ctx, doc.Collection, doc.ID, true, "fixture"); err != nil {
		t.Fatal(err)
	}
	if current() != before {
		t.Fatal("removed asset remained in cached bundle")
	}
}

func TestIdenticalHeartbeatPreservesRevisionAndAdvancesDurableLastSeen(t *testing.T) {
	f := newAPIFixture(t)
	const id = "unchanged-heartbeat"
	f.server.fleet.Register(&fleet.Node{ID: id, Hostname: id})
	input := &protocol.InputRuntimeInventory{ConfigPath: "/etc/nli/client.json", Inputs: []protocol.InputRuntimeFile{{Path: "/var/log/nli/input/mta.log", State: "present"}}}
	request := protocol.HeartbeatRequest{NodeID: id, InputInventory: input}
	report := func() metastore.Document {
		t.Helper()
		if err := f.server.fleet.RecordHeartbeat(fleet.HeartbeatReport{NodeID: id}); err != nil {
			t.Fatal(err)
		}
		if err := f.server.updateSyncFromHeartbeat(request); err != nil {
			t.Fatal(err)
		}
		doc, err := f.server.metadata.Get(context.Background(), "fleet-sync", id, 0)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	first := report()
	next := report()
	if first.Revision != 1 || next.Revision != first.Revision || next.Hash != first.Hash {
		t.Fatal("identical heartbeat created new sync state")
	}
	reopened := fleet.New(filepath.Join(f.state, "fleet.json"))
	node, _ := reopened.Get(id)
	if node == nil || !node.LastSeen.After(first.UpdatedAt) {
		t.Fatal("latest heartbeat was not persisted independently")
	}
	for _, url := range []string{"/api/v1/fleet/sync", "/api/v1/parser-sync", "/api/v1/fleet/" + id} {
		res, data := f.request("GET", url, nil)
		if res.StatusCode != 200 || !bytes.Contains(data, []byte(node.LastSeen.UTC().Format(time.RFC3339Nano))) {
			t.Fatalf("%s missing latest durable heartbeat, status %d", url, res.StatusCode)
		}
	}
	request.InputInventory.Inputs[0].State = "missing"
	change := report()
	if change.Revision != 2 || change.Hash == first.Hash {
		t.Fatal("inventory transition was lost")
	}
}
