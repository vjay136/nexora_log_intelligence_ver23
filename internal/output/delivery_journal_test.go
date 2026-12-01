package output

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func deliveryTestID(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func TestIdentifiedLocalDeliverySurvivesRetryAndRetiresOnlyAfterCheckpoint(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "events.jsonl")
	state := filepath.Join(root, "delivery.wal")
	cfg := Config{Type: "file", Path: path, DeliveryStatePath: state}
	first, _ := NewFileWriter(cfg)
	for _, id := range []string{"source1-occurrence1", "source1-occurrence2"} {
		if err := first.WriteIdentified([]byte(`{"message":"identical"}`), "normal", deliveryTestID(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	retry, _ := NewFileWriter(cfg)
	for _, id := range []string{"source1-occurrence1", "source1-occurrence2"} {
		if err := retry.WriteIdentified([]byte(`{"message":"identical"}`), "normal", deliveryTestID(id)); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(path)
	if strings.Count(string(data), "\n") != 2 {
		t.Fatal("retry duplicated records or identical legitimate occurrences collapsed")
	}
	if err := retry.AcknowledgeDeliveries([]string{deliveryTestID("source1-occurrence1"), deliveryTestID("source1-occurrence2")}); err != nil {
		t.Fatal(err)
	}
	if err := retry.Close(); err != nil {
		t.Fatal(err)
	}
	receipts, err := os.ReadFile(state)
	if err != nil || len(receipts) != 0 {
		t.Fatal("checkpointed delivery receipts were not retired")
	}
}

func TestIdentifiedDeliveryRecoversInterruptedAppend(t *testing.T) {
	for _, kind := range []string{"intent_only", "partial", "complete", "torn_journal"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "events.jsonl")
			state := filepath.Join(root, "delivery.wal")
			prefix := []byte("{\"previous\":1}\n")
			original := []byte("{\"value\":\"original\"}\n")
			id := deliveryTestID("source-generation-1-occurrence-2")
			hash := fmt.Sprintf("%x", sha256.Sum256(original))
			j, err := openDeliveryJournal(state)
			if err != nil {
				t.Fatal(err)
			}
			entry := deliveryEntry{Kind: "intent", ID: id, Path: path, Offset: int64(len(prefix)), Length: len(original), SHA256: hash}
			if err = j.append(entry); err != nil {
				t.Fatal(err)
			}
			if err = j.close(); err != nil {
				t.Fatal(err)
			}
			initial := append([]byte(nil), prefix...)
			if kind == "partial" {
				initial = append(initial, original[:8]...)
			}
			if kind == "complete" || kind == "torn_journal" {
				initial = append(initial, original...)
			}
			if err = os.WriteFile(path, initial, 0600); err != nil {
				t.Fatal(err)
			}
			if kind == "torn_journal" {
				f, _ := os.OpenFile(state, os.O_APPEND|os.O_WRONLY, 0600)
				_, _ = f.WriteString(`{"kind":"comm`)
				_ = f.Close()
			}
			w, err := NewFileWriter(Config{Type: "file", Path: path, DeliveryStatePath: state})
			if err != nil {
				t.Fatal(err)
			}
			if err = w.WriteIdentified([]byte(`{"value":"reconstructed"}`), "normal", id); err != nil {
				t.Fatal(err)
			}
			if err = w.Close(); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			if strings.Count(string(data), "\n") != 2 || !strings.HasPrefix(string(data), string(prefix)) {
				t.Fatal("interrupted append damaged previous data or duplicated the event")
			}
			if (kind == "complete" || kind == "torn_journal") && !strings.Contains(string(data), "original") {
				t.Fatal("durable original append was overwritten")
			}
		})
	}
}

func TestIdentifiedDeliveryRejectsConflictingCompletedAppend(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "events.jsonl")
	state := filepath.Join(root, "delivery.wal")
	j, _ := openDeliveryJournal(state)
	id := deliveryTestID("event")
	payload := []byte("{\"x\":1}\n")
	if err := j.append(deliveryEntry{Kind: "intent", ID: id, Path: path, Length: len(payload), SHA256: fmt.Sprintf("%x", sha256.Sum256(payload))}); err != nil {
		t.Fatal(err)
	}
	_ = j.close()
	_ = os.WriteFile(path, []byte("{\"x\":2}\n"), 0600)
	w, _ := NewFileWriter(Config{Type: "file", Path: path, DeliveryStatePath: state})
	if err := w.WriteIdentified(payload[:len(payload)-1], "normal", id); err == nil {
		t.Fatal("conflicting external bytes were silently replaced")
	}
	_ = w.Close()
}

func TestSourceAcknowledgementPrunesAfterCheckpointBeforeCleanupCrash(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Type: "file", Path: filepath.Join(root, "events.jsonl"), DeliveryStatePath: filepath.Join(root, "delivery.wal")}
	source := strings.Repeat("a", 48)
	other := strings.Repeat("b", 48)
	w, _ := NewFileWriter(cfg)
	for _, id := range []string{source + "0000000000000001", source + "0000000000000002", other + "0000000000000001"} {
		if err := w.WriteIdentified([]byte(`{"value":1}`), "normal", id); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Close()
	// The caller's cursor already acknowledges only source A occurrence1.
	restart, _ := NewFileWriter(cfg)
	if err := restart.AcknowledgeSource(source, 1); err != nil {
		t.Fatal(err)
	}
	if restart.delivery.committed[source+"0000000000000001"] || !restart.delivery.committed[source+"0000000000000002"] || !restart.delivery.committed[other+"0000000000000001"] {
		t.Fatal("startup pruning crossed source/cursor boundary")
	}
	_ = restart.Close()
}

func BenchmarkFileDeliveryDurability(b *testing.B) {
	for _, identified := range []bool{false, true} {
		name := "buffered_append_locked_reference"
		if identified {
			name = "R8_identified_durable"
		}
		b.Run(name, func(b *testing.B) {
			root := b.TempDir()
			w, _ := NewFileWriter(Config{Type: "file", Path: filepath.Join(root, "events.jsonl"), DeliveryStatePath: filepath.Join(root, "delivery.wal")})
			defer w.Close()
			payload := []byte(`{"service":"synthetic","message":"durability accounting"}`)
			source := strings.Repeat("a", 48)
			b.ReportAllocs()
			b.SetBytes(int64(1000 * len(payload)))
			b.ResetTimer()
			for batch := 0; batch < b.N; batch++ {
				for i := 0; i < 1000; i++ {
					var err error
					if identified {
						err = w.WriteIdentified(payload, "normal", fmt.Sprintf("%s%016x", source, uint64(batch*1000+i+1)))
					} else {
						err = w.Write(payload, "normal")
					}
					if err != nil {
						b.Fatal(err)
					}
				}
				if err := w.Flush(); err != nil {
					b.Fatal(err)
				}
				if identified {
					if err := w.AcknowledgeSource(source, uint64((batch+1)*1000)); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func TestRouterRejectsDuplicateLocalFileOwners(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if router, err := NewRouter([]Config{{Type: "file", Path: path}, {Type: "file", Path: path}}); err == nil {
		_ = router.Close()
		t.Fatal("two independent queues admitted for one local output file")
	}
}

func TestIdentifiedWriterFollowsAtomicQuarantineReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "queue.jsonl")
	w, _ := NewFileWriter(Config{Type: "file", Path: path, DeliveryStatePath: filepath.Join(root, "delivery.wal")})
	if err := w.WriteIdentified([]byte(`{"id":"resolved"}`), "quarantine", deliveryTestID("first")); err != nil {
		t.Fatal(err)
	}
	replacement := path + ".replay.tmp"
	_ = os.WriteFile(replacement, []byte("{\"id\":\"still-waiting\"}\n"), 0600)
	if err := os.Rename(replacement, path); err != nil {
		t.Skipf("platform does not replace an open queue: %v", err)
	}
	if err := w.WriteIdentified([]byte(`{"id":"new-occurrence"}`), "quarantine", deliveryTestID("second")); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	data, _ := os.ReadFile(path)
	if strings.Count(string(data), "\n") != 2 || !strings.Contains(string(data), "new-occurrence") || strings.Contains(string(data), "resolved") {
		t.Fatal("live writer appended to an unlinked pre-replay queue")
	}
}

func TestConcurrentWriterInstancesShareReceiptsWithoutLosingOtherOwners(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Type: "file", Path: filepath.Join(root, "events.jsonl"), DeliveryStatePath: filepath.Join(root, "delivery.wal")}
	first, _ := NewFileWriter(cfg)
	second, _ := NewFileWriter(cfg)
	var wg sync.WaitGroup
	writers := []*FileWriter{first, second}
	for owner := range writers {
		wg.Add(1)
		go func(owner int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if err := writers[owner].WriteIdentified([]byte(`{"message":"legitimate identical occurrence"}`), "normal", deliveryTestID(fmt.Sprintf("owner%d-occurrence%d", owner, i))); err != nil {
					t.Error(err)
					return
				}
			}
		}(owner)
	}
	wg.Wait()
	ids := []string{}
	for i := 0; i < 50; i++ {
		ids = append(ids, deliveryTestID(fmt.Sprintf("owner0-occurrence%d", i)))
	}
	if err := first.AcknowledgeDeliveries(ids); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if err := second.WriteIdentified([]byte(`{"message":"legitimate identical occurrence"}`), "normal", deliveryTestID(fmt.Sprintf("owner1-occurrence%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	_ = first.Close()
	_ = second.Close()
	data, _ := os.ReadFile(cfg.Path)
	if strings.Count(string(data), "\n") != 100 {
		t.Fatal("shared receipt reload/compaction duplicated events or erased another writer's receipts")
	}
}

func TestGroupedDeliveryCrashReplay(t *testing.T) {
	const prefix = "previous\n"
	const original = "one\ntwo\nthree\n"
	ids := []string{deliveryTestID("one"), deliveryTestID("two"), deliveryTestID("three")}
	for _, tc := range []struct {
		name                    string
		intents, bytes, commits int
		torn                    bool
	}{
		{"torn_intent", 2, 0, 0, true},
		{"all_intents", 3, 0, 0, false},
		{"whole_row_in_partial_group", 3, 4, 0, false},
		{"mid_row_in_partial_group", 3, 6, 0, false},
		{"complete_group", 3, len(original), 0, false},
		{"torn_commit", 3, len(original), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := Config{Type: "file", Path: filepath.Join(root, "events"), DeliveryStatePath: filepath.Join(root, "wal")}
			j, err := openDeliveryJournal(cfg.DeliveryStatePath)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range ids[:tc.intents] {
				if err := j.append(deliveryEntry{Kind: "intent", ID: id, Path: cfg.Path, Offset: int64(len(prefix)), Length: len(original), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(original)))}); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range ids[:tc.commits] {
				if err := j.append(deliveryEntry{Kind: "commit", ID: id}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.torn {
				if _, err := j.file.WriteString(`{"kind":`); err != nil {
					t.Fatal(err)
				}
			}
			if err := j.close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg.Path, []byte(prefix+original[:tc.bytes]), 0600); err != nil {
				t.Fatal(err)
			}
			w, err := NewFileWriter(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			rows := []outputRequest{{id: ids[0], envelope: []byte("ONE")}, {id: ids[1], envelope: []byte("TWO")}, {id: ids[2], envelope: []byte("THREE")}}
			for _, g := range [][]outputRequest{rows[:1], rows[1:], rows} {
				if err := w.writeIdentifiedGroup(g); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(cfg.Path)
			if err != nil {
				t.Fatal(err)
			}
			want := prefix + strings.ToUpper(original)
			if tc.bytes == len(original) {
				want = prefix + original
			}
			if string(got) != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestReplayAcrossFullDurableGroups(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Type: "file", Path: filepath.Join(root, "events"), DeliveryStatePath: filepath.Join(root, "wal")}
	rows := make([]outputRequest, 2*maxDeliveryGroupRows+17)
	var expected strings.Builder
	for i := range rows {
		value := fmt.Sprintf("row-%d", i)
		rows[i] = outputRequest{id: deliveryTestID(value), envelope: []byte(value)}
		expected.WriteString(value + "\n")
	}
	// Simulate retry from a preceding source checkpoint after the durable
	// output was closed. The second writer must recover the existing receipts.
	for i := 0; i < 2; i++ {
		writer, err := NewFileWriter(cfg)
		if err != nil {
			t.Fatal(err)
		}
		writeErr := writer.writeIdentifiedGroup(rows)
		closeErr := writer.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("pass %d: write=%v close=%v", i, writeErr, closeErr)
		}
	}
	got, err := os.ReadFile(cfg.Path)
	if err != nil || string(got) != expected.String() {
		t.Fatalf("durable output differed after replay: %v", err)
	}
}

func TestGroupedDeliveryRotatesAtRecordBoundary(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Type: "file", Path: filepath.Join(root, "events"), DeliveryStatePath: filepath.Join(root, "wal"), MaxMB: 1}
	w, err := NewFileWriter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	makeRow := func(label string) outputRequest {
		return outputRequest{id: deliveryTestID(label), envelope: []byte(strings.Repeat(label, 350000))}
	}
	a, b, c, d := makeRow("a"), makeRow("b"), makeRow("c"), makeRow("d")
	for _, rows := range [][]outputRequest{{a, b, a, c, d}, {a, b, c, d}} {
		if err := w.writeIdentifiedGroup(rows); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{cfg.Path + ".1": string(a.envelope) + "\n" + string(b.envelope) + "\n", cfg.Path: string(c.envelope) + "\n" + string(d.envelope) + "\n"} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("incorrect rows in %s (%d bytes)", path, len(got))
		}
	}
}

func BenchmarkIdentifiedCommitGroup(b *testing.B) {
	for _, grouped := range []bool{false, true} {
		b.Run(fmt.Sprintf("grouped_%v", grouped), func(b *testing.B) {
			root := b.TempDir()
			w, err := NewFileWriter(Config{Type: "file", Path: filepath.Join(root, "events"), DeliveryStatePath: filepath.Join(root, "wal")})
			if err != nil {
				b.Fatal(err)
			}
			defer w.Close()
			rows := make([]outputRequest, 32)
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				for i := range rows {
					rows[i] = outputRequest{id: deliveryTestID(fmt.Sprintf("%d-%d", n, i)), envelope: []byte("same event")}
				}
				if grouped {
					if err := w.writeIdentifiedGroup(rows); err != nil {
						b.Fatal(err)
					}
				} else {
					for _, r := range rows {
						if err := w.WriteIdentified(r.envelope, r.route, r.id); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
		})
	}
}

func TestQueuedFileGroupHonorsBarrierAndOrdinaryWrite(t *testing.T) {
	root := t.TempDir()
	cfg := Config{Type: "file", Path: filepath.Join(root, "events"), DeliveryStatePath: filepath.Join(root, "wal"), Routes: []string{"normal"}}
	w, err := NewFileWriter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	worker := destinationWorker{writer: w, queue: make(chan outputRequest, 10), done: make(chan error, 1)}
	barrier := make(chan error)
	ids := []string{deliveryTestID("A"), deliveryTestID("B"), deliveryTestID("C")}
	worker.queue <- outputRequest{id: ids[0], route: "normal", envelope: []byte("A")}
	worker.queue <- outputRequest{id: ids[1], route: "normal", envelope: []byte("B")}
	worker.queue <- outputRequest{barrier: barrier}
	worker.queue <- outputRequest{route: "normal", envelope: []byte("plain")}
	worker.queue <- outputRequest{id: ids[2], route: "normal", envelope: []byte("C")}
	worker.queue <- outputRequest{id: deliveryTestID("filtered"), route: "unknown", envelope: []byte("filtered")}
	close(worker.queue)
	go worker.run()
	if err := <-barrier; err != nil {
		t.Fatal(err)
	}
	if err := <-worker.done; err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "A\nB\nplain\nC\n" {
		t.Fatalf("out of order file writes: %q", got)
	}
	wal, err := os.ReadFile(cfg.DeliveryStatePath)
	if err != nil {
		t.Fatal(err)
	}
	// A and B must each describe the entire first physical append; C is
	// committed separately after the intervening barrier and plain write.
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("A\nB\n")))
	if strings.Count(string(wal), digest) != 2 {
		t.Fatalf("missing shared append proof in WAL")
	}
}
