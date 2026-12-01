package fleet

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHeartbeatQueueFullRejectsNewReport(t *testing.T) {
	f := New(filepath.Join(t.TempDir(), "fleet.json"))
	f.pending = make([]*heartbeatWrite, maxQueuedHeartbeats)
	if err := f.RecordHeartbeat(HeartbeatReport{NodeID: "n"}); !errors.Is(err, ErrHeartbeatQueueFull) {
		t.Fatalf("expected backpressure, got %v", err)
	}
	if len(f.pending) != maxQueuedHeartbeats || f.flushing {
		t.Fatal("overload changed pending requests")
	}
}

func TestHeartbeatBatchPreservesOrderAndRollsBackRepeatedNode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.json")
	f := New(path)
	if err := f.RegisterEnrollment(Node{ID: "a", Version: "original"}, "token"); err != nil {
		t.Fatal(err)
	}
	run := func(wantFailure bool) {
		t.Helper()
		first := &heartbeatWrite{report: HeartbeatReport{NodeID: "a", Version: "first", ReleaseID: "r1"}, done: make(chan error, 1)}
		last := &heartbeatWrite{report: HeartbeatReport{NodeID: "a", Version: "last"}, done: make(chan error, 1)}
		missing := &heartbeatWrite{report: HeartbeatReport{NodeID: "missing"}, done: make(chan error, 1)}
		f.commitHeartbeats([]*heartbeatWrite{first, missing, last})
		if err := <-missing.done; !errors.Is(err, ErrUnknownNode) {
			t.Fatalf("missing node returned %v", err)
		}
		for _, write := range []*heartbeatWrite{first, last} {
			if err := <-write.done; (err != nil) != wantFailure {
				t.Fatalf("failure=%t, got %v", wantFailure, err)
			}
		}
		version := "last"
		if wantFailure {
			version = "original"
		}
		for _, registry := range []*Fleet{f, New(path)} {
			node, ok := registry.Get("a")
			if !ok || node.Version != version || node.ReleaseID != "" || !registry.Authorize("a", "token") {
				t.Fatalf("wrong final state %+v", node)
			}
		}
	}
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	run(true)
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	run(false)
}
