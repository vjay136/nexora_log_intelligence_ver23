package fleet_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nexora.local/nli-v20/internal/fleet"
)

func seededHeartbeatFleet(t testing.TB, count int) (*fleet.Fleet, string, []string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fleet.json")
	ids := make([]string, count)
	nodes := make([]fleet.Node, count)
	for i := range nodes {
		ids[i] = fmt.Sprintf("node-%04d", i)
		nodes[i] = fleet.Node{ID: ids[i], Hostname: ids[i], Metrics: &fleet.NodeMetrics{Received: 25, Parsed: 20}}
	}
	data, err := json.MarshalIndent(nodes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return fleet.New(path), path, ids
}

func TestConcurrentHeartbeatReportsSurviveRestart(t *testing.T) {
	f, path, ids := seededHeartbeatFleet(t, 64)
	start := make(chan struct{})
	done := make(chan error, len(ids))
	for _, id := range ids {
		go func(id string) {
			<-start
			done <- f.RecordHeartbeat(fleet.HeartbeatReport{NodeID: id, Version: "updated", ReleaseID: "r1", FeatureCapabilities: []string{"p", "p"}, Issues: []string{"example"}, Metrics: &fleet.NodeMetrics{Received: 100, Parsed: 75}})
		}(id)
	}
	close(start)
	for range ids {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	reopened := fleet.New(path)
	for _, id := range ids {
		node, ok := reopened.Get(id)
		if !ok || node.Version != "updated" || node.ReleaseID != "r1" || len(node.FeatureCapabilities) != 1 || node.Status != fleet.StatusDegraded || node.Metrics.ParseRate != 75 {
			t.Fatalf("incomplete heartbeat %s: %+v", id, node)
		}
	}
}

func TestHeartbeatPersistenceFailureRollsBack(t *testing.T) {
	f, path, ids := seededHeartbeatFleet(t, 1)
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	report := fleet.HeartbeatReport{NodeID: ids[0], Version: "new", ReleaseID: "r1", Metrics: &fleet.NodeMetrics{Received: 100}}
	if err := f.RecordHeartbeat(report); err == nil {
		t.Fatal("acknowledged failed write")
	}
	for _, store := range []*fleet.Fleet{f, fleet.New(path)} {
		n, _ := store.Get(ids[0])
		if n.Version != "" || n.ReleaseID != "" || n.Metrics.Received != 25 || !n.LastSeen.IsZero() {
			t.Fatalf("partial update: %+v", n)
		}
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := f.RecordHeartbeat(report); err != nil {
		t.Fatal(err)
	}
	report.NodeID = "missing"
	if err := f.RecordHeartbeat(report); !errors.Is(err, fleet.ErrUnknownNode) {
		t.Fatalf("unknown node: %v", err)
	}
}

func BenchmarkFleetHeartbeat(b *testing.B) {
	for _, count := range []int{1000, 2000} {
		b.Run(fmt.Sprintf("%dNodes", count), func(b *testing.B) {
			f, _, ids := seededHeartbeatFleet(b, count)
			var index atomic.Uint64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					id := ids[index.Add(1)%uint64(len(ids))]
					report := fleet.HeartbeatReport{NodeID: id, Version: "1", ReleaseID: "r1", FeatureCapabilities: []string{"p"}, Metrics: &fleet.NodeMetrics{Received: 100, Parsed: 75}}
					if err := f.RecordHeartbeat(report); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

// BenchmarkFleetHeartbeatCadence runs a 45-second staggered store workload per
// iteration. Use -benchtime=1x for a fixed three reporting intervals.
func BenchmarkFleetHeartbeatCadence(b *testing.B) {
	const count, rounds = 1200, 3
	const interval = 15 * time.Second
	f, path, ids := seededHeartbeatFleet(b, count)
	latencies := make([]time.Duration, count*rounds*b.N)
	var reads atomic.Uint64
	ctx, cancel := context.WithCancel(context.Background())
	var reader sync.WaitGroup
	reader.Add(1)
	go func() {
		defer reader.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if len(f.All()) != count || f.Stats()["total"] != count {
					b.Error("fleet read lost nodes")
					return
				}
				reads.Add(1)
			}
		}
	}()
	var clients sync.WaitGroup
	b.ResetTimer()
	started := time.Now()
	for i, id := range ids {
		clients.Add(1)
		go func(i int, id string) {
			defer clients.Done()
			next := started.Add(time.Duration(i) * interval / count)
			for j := 0; j < rounds*b.N; j++ {
				time.Sleep(time.Until(next))
				began := time.Now()
				if _, ok := f.Get(id); !ok {
					b.Error("missing client")
					return
				}
				received := uint64(j + 1)
				if err := f.RecordHeartbeat(fleet.HeartbeatReport{NodeID: id, ReleaseID: "r1", Version: "1", FeatureCapabilities: []string{"p"}, Metrics: &fleet.NodeMetrics{Received: received, Parsed: received}}); err != nil {
					b.Error(err)
					return
				}
				latencies[i*rounds*b.N+j] = time.Since(began)
				next = next.Add(interval)
			}
		}(i, id)
	}
	clients.Wait()
	elapsed := time.Since(started)
	b.StopTimer()
	cancel()
	reader.Wait()
	reopened := fleet.New(path)
	for _, id := range ids {
		n, ok := reopened.Get(id)
		if !ok || n.Metrics == nil || n.Metrics.Received != uint64(rounds*b.N) {
			b.Fatalf("missing final heartbeat for %s", id)
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	b.ReportMetric(float64(len(latencies))/elapsed.Seconds(), "heartbeats/s")
	b.ReportMetric(float64(latencies[(len(latencies)-1)*95/100].Microseconds())/1000, "p95-ms")
	b.ReportMetric(float64(latencies[(len(latencies)-1)*99/100].Microseconds())/1000, "p99-ms")
	b.ReportMetric(float64(reads.Load()), "fleet-reads")
}
